package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// PoolBundle 把存储池、成员目录与池级扩展配置聚合在一起。
type PoolBundle struct {
	Pool    StoragePool  `json:"pool"`
	Members []PoolMember `json:"members"`
	// Meta 保存表结构无法承载的池级配置（JSON 字符串），例如 min_free_mb。
	Meta string `json:"meta,omitempty"`
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// ListPoolBundles 读取全部存储池及按优先级排序的成员。
func (s *Store) ListPoolBundles() ([]PoolBundle, error) {
	pools, err := list[StoragePool](s.queries, "SELECT * FROM storage_pools ORDER BY id")
	if err != nil {
		return nil, err
	}
	out := make([]PoolBundle, 0, len(pools))
	for _, p := range pools {
		members, err := list[PoolMember](s.queries, "SELECT * FROM pool_members WHERE pool_id=? ORDER BY priority_order,id", p.ID)
		if err != nil {
			return nil, err
		}
		if members == nil {
			members = []PoolMember{}
		}
		meta := ""
		row, err := s.Setting(poolMetaKey(p.ID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			meta = row.Value
		}
		out = append(out, PoolBundle{Pool: p, Members: members, Meta: meta})
	}
	return out, nil
}

// SavePoolBundles 在单个事务内整体替换存储池配置并回填新生成的主键。
func (s *Store) SavePoolBundles(ctx context.Context, bundles []PoolBundle, metas map[int64]string) ([]PoolBundle, error) {
	err := s.Write(ctx, func(tx *Tx) error {
		now := time.Now().Unix()
		keep := make(map[int64]bool, len(bundles))
		for i := range bundles {
			p := &bundles[i].Pool
			p.Name = strings.TrimSpace(p.Name)
			if p.Name == "" {
				return errors.New("存储池名称不能为空")
			}
			if p.Strategy == "" {
				p.Strategy = "ordered"
			}
			if p.ID > 0 {
				res, err := tx.db.Exec(`UPDATE storage_pools SET name=?,strategy=?,enabled=?,updated_at=? WHERE id=?`,
					p.Name, p.Strategy, boolToInt(p.Enabled), now, p.ID)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 0 {
					if _, err := tx.db.Exec(`INSERT INTO storage_pools(id,name,strategy,enabled,updated_at) VALUES(?,?,?,?,?)`,
						p.ID, p.Name, p.Strategy, boolToInt(p.Enabled), now); err != nil {
						return err
					}
				}
			} else {
				res, err := tx.db.Exec(`INSERT INTO storage_pools(name,strategy,enabled,updated_at) VALUES(?,?,?,?)`,
					p.Name, p.Strategy, boolToInt(p.Enabled), now)
				if err != nil {
					return err
				}
				if p.ID, err = res.LastInsertId(); err != nil {
					return err
				}
			}
			p.UpdatedAt = now
			keep[p.ID] = true
			if err := tx.exec("DELETE FROM pool_members WHERE pool_id=?", p.ID); err != nil {
				return err
			}
			for j := range bundles[i].Members {
				m := &bundles[i].Members[j]
				m.PoolID = p.ID
				// 成员顺序以请求数组顺序为准。
				m.PriorityOrder = int64(j + 1)
				if m.Weight <= 0 {
					m.Weight = 1
				}
				if m.ReserveBytes < 0 {
					m.ReserveBytes = 0
				}
				res, err := tx.db.Exec(`INSERT INTO pool_members(pool_id,root_path,subdir,priority_order,weight,reserve_bytes,mount_fingerprint)
 VALUES(?,?,?,?,?,?,?)`, m.PoolID, m.RootPath, m.Subdir, m.PriorityOrder, m.Weight, m.ReserveBytes, m.MountFingerprint)
				if err != nil {
					return err
				}
				if m.ID, err = res.LastInsertId(); err != nil {
					return err
				}
			}
			meta := bundles[i].Meta
			if v, ok := metas[p.ID]; ok && v != "" {
				meta = v
			}
			if meta != "" {
				if err := tx.SaveSetting(Setting{Key: poolMetaKey(p.ID), Value: meta}); err != nil {
					return err
				}
			} else if err := tx.DeleteSetting(poolMetaKey(p.ID)); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		all, err := list[StoragePool](tx.queries, "SELECT * FROM storage_pools")
		if err != nil {
			return err
		}
		for _, p := range all {
			if keep[p.ID] {
				continue
			}
			if err := tx.exec("DELETE FROM pool_members WHERE pool_id=?", p.ID); err != nil {
				return err
			}
			if err := tx.exec("DELETE FROM storage_pools WHERE id=?", p.ID); err != nil {
				return err
			}
			if err := tx.DeleteSetting(poolMetaKey(p.ID)); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 返回数据库中的最终顺序，避免前端再次刷新时才看到新主键。
	return s.ListPoolBundles()
}

// DeletePoolMeta 删除已经不存在的池元数据。
func (tx *Tx) DeletePoolMeta(ids []int64) error {
	for _, id := range ids {
		if err := tx.DeleteSetting(poolMetaKey(id)); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func poolMetaKey(id int64) string {
	return "storage_pool_meta:" + itoa(id)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ListAssets 读取全部资产，包含正在回收中的记录，由调用方按业务过滤。
func (s *Store) ListAssets() ([]Asset, error) {
	return list[Asset](s.queries, "SELECT * FROM assets ORDER BY created_at ASC,id ASC")
}

// ListRetentionAssets 按来源和入库时间从旧到新返回可参与清理的 Telegram 资产。
func (s *Store) ListRetentionAssets(sourceID int64) ([]Asset, error) {
	if sourceID > 0 {
		return list[Asset](s.queries, `SELECT * FROM assets WHERE kind='telegram' AND state!='trashed' AND source_id=? ORDER BY created_at ASC,id ASC`, sourceID)
	}
	return list[Asset](s.queries, `SELECT * FROM assets WHERE kind='telegram' AND state!='trashed' ORDER BY created_at ASC,id ASC`)
}

// GetAsset 按编号读取资产。
func (s *Store) GetAsset(id int64) (Asset, error) {
	return get[Asset](s.queries, "SELECT * FROM assets WHERE id=?", id)
}

// AssetByPath 读取指定路径上的有效资产。
func (s *Store) AssetByPath(accountID int64, path string) (Asset, error) {
	return get[Asset](s.queries, "SELECT * FROM assets WHERE account_id=? AND final_path=? AND state!='trashed' LIMIT 1", accountID, path)
}

// AssetByAnyPath 检查跨账号是否已有有效资产引用该路径。
func (s *Store) AssetByAnyPath(path string) (Asset, error) {
	return get[Asset](s.queries, "SELECT * FROM assets WHERE final_path=? AND state!='trashed' ORDER BY id LIMIT 1", path)
}

// AssetReferenceCount 统计同一物理身份被多少条有效资产记录引用。
func (s *Store) AssetReferenceCount(accountID int64, path string, device, inode int64) (int64, error) {
	return get[int64](s.queries, `SELECT count(*) FROM assets WHERE state!='trashed' AND
 ((device<>0 AND inode<>0 AND device=? AND inode=?) OR final_path=?) AND NOT (account_id=? AND final_path=?)`,
		device, inode, path, accountID, path)
}

// HasRetentionExclusion 判断消息是否已被主动回收排除。
func (s *Store) HasRetentionExclusion(accountID int64, peerKey string, msgID int64) (bool, error) {
	n, err := get[int64](s.queries, `SELECT count(*) FROM retention_exclusions WHERE account_id=? AND peer_key=? AND msg_id=?`, accountID, peerKey, msgID)
	return n > 0, err
}

// UpsertRetentionExclusion 写入主动回收排除项。
func (tx *Tx) UpsertRetentionExclusion(v RetentionExclusion) error {
	if v.CreatedAt == 0 {
		v.CreatedAt = time.Now().Unix()
	}
	_, err := tx.db.Exec(`INSERT INTO retention_exclusions(account_id,peer_key,msg_id,reason,created_at) VALUES(?,?,?,?,?)
 ON CONFLICT(account_id,peer_key,msg_id) DO UPDATE SET reason=excluded.reason,created_at=excluded.created_at`,
		v.AccountID, v.PeerKey, v.MsgID, v.Reason, v.CreatedAt)
	return err
}

// DeleteRetentionExclusion 在恢复或明确解除后移除排除项。
func (tx *Tx) DeleteRetentionExclusion(accountID int64, peerKey string, msgID int64) error {
	return tx.exec("DELETE FROM retention_exclusions WHERE account_id=? AND peer_key=? AND msg_id=?", accountID, peerKey, msgID)
}

// BumpAssetVersion 递增资产版本并使同版本补档失效。
func (tx *Tx) BumpAssetVersion(assetID int64) error {
	return tx.exec("UPDATE assets SET file_version=file_version+1,updated_at=unixepoch() WHERE id=?", assetID)
}

// CancelPendingRepairs 取消指定资产尚未完成的补档记录。
func (tx *Tx) CancelPendingRepairs(assetID int64, reason string) error {
	return tx.exec(`UPDATE repairs SET state='cancelled',reason=?,updated_at=unixepoch() WHERE asset_id=? AND state IN ('pending','running','waiting')`, reason, assetID)
}

// InsertTrashEntry 记录待回收或已回收条目。
func (tx *Tx) InsertTrashEntry(v *TrashEntry) error {
	if v.State == "" {
		v.State = "pending"
	}
	if v.CompanionJSON == "" {
		v.CompanionJSON = "[]"
	}
	if v.CreatedAt == 0 {
		v.CreatedAt = time.Now().Unix()
	}
	res, err := tx.db.Exec(`INSERT INTO trash_entries(account_id,asset_id,peer_key,msg_id,original_path,trash_path,companion_json,size,reason,purge_after,state,created_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, v.AccountID, v.AssetID, v.PeerKey, v.MsgID, v.OriginalPath, v.TrashPath, v.CompanionJSON, v.Size, v.Reason, v.PurgeAfter, v.State, v.CreatedAt)
	if err != nil {
		return err
	}
	v.ID, err = res.LastInsertId()
	return err
}

// UpdateTrashEntry 更新回收条目路径、伴生文件与状态。
func (tx *Tx) UpdateTrashEntry(v TrashEntry) error {
	return tx.exec(`UPDATE trash_entries SET original_path=?,trash_path=?,companion_json=?,size=?,reason=?,purge_after=?,state=? WHERE id=?`,
		v.OriginalPath, v.TrashPath, v.CompanionJSON, v.Size, v.Reason, v.PurgeAfter, v.State, v.ID)
}

// MarkAssetState 更新资产状态与位置元数据。
func (tx *Tx) MarkAssetState(assetID int64, state, finalPath string, size, mtimeNS, device, inode int64) error {
	return tx.exec(`UPDATE assets SET state=?,final_path=CASE WHEN ?='' THEN final_path ELSE ? END,size=CASE WHEN ?>0 THEN ? ELSE size END,
 mtime_ns=CASE WHEN ?>0 THEN ? ELSE mtime_ns END,device=CASE WHEN ?>0 THEN ? ELSE device END,
 inode=CASE WHEN ?>0 THEN ? ELSE inode END,updated_at=unixepoch() WHERE id=?`,
		state, finalPath, finalPath, size, size, mtimeNS, mtimeNS, device, device, inode, inode, assetID)
}

// MarkAssetCreated 更新测试与导入流程所需的资产入库时间。
func (tx *Tx) MarkAssetCreated(assetID int64, createdAt int64) error {
	return tx.exec("UPDATE assets SET created_at=? WHERE id=?", createdAt, assetID)
}

// ListTrashEntries 返回仍在回收站或待对账的条目，按编号倒序。
func (s *Store) ListTrashEntries() ([]TrashEntry, error) {
	return list[TrashEntry](s.queries, `SELECT * FROM trash_entries WHERE state IN ('pending','trashed') ORDER BY id DESC`)
}

// GetTrashEntry 读取单个回收条目。
func (s *Store) GetTrashEntry(id int64) (TrashEntry, error) {
	return get[TrashEntry](s.queries, "SELECT * FROM trash_entries WHERE id=?", id)
}

// InsertExternalAsset 以外部只读身份建立资产索引；同路径已存在时返回 false。
func (tx *Tx) InsertExternalAsset(v *Asset) (bool, error) {
	var existing Asset
	err := tx.db.Get(&existing, "SELECT * FROM assets WHERE account_id=? AND final_path=? LIMIT 1", v.AccountID, v.FinalPath)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if v.FileVersion <= 0 {
		v.FileVersion = 1
	}
	if v.State == "" {
		v.State = "healthy"
	}
	v.Kind = "external"
	v.SourceID = 0
	v.PeerKey = ""
	v.MsgID = 0
	v.Protected = true
	v.Favorite = false
	res, err := tx.db.Exec(`INSERT INTO assets(account_id,source_id,peer_key,msg_id,kind,root_id,relative_path,final_path,caption,device,inode,size,mtime_ns,sha256,file_version,state,protected,favorite)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		v.AccountID, int64(0), "", int64(0), "external", v.RootID, v.RelativePath, v.FinalPath, v.Caption,
		v.Device, v.Inode, v.Size, v.MtimeNS, v.SHA256, v.FileVersion, v.State, 1, 0)
	if err != nil {
		return false, err
	}
	if v.ID, err = res.LastInsertId(); err != nil {
		return false, err
	}
	return true, nil
}

// GetRemoteObject 按任务读取远端对象上传记录。
func (s *Store) GetRemoteObject(taskID int64) (RemoteObject, error) {
	return get[RemoteObject](s.queries, "SELECT * FROM remote_objects WHERE task_id=?", taskID)
}

// SaveRemoteObject 写入或更新远端对象上传进度。
func (s *Store) SaveRemoteObject(ctx context.Context, v RemoteObject) error {
	if v.PartsJSON == "" {
		v.PartsJSON = "[]"
	}
	if v.State == "" {
		v.State = "uploading"
	}
	return s.Write(ctx, func(tx *Tx) error {
		return tx.exec(`INSERT INTO remote_objects(task_id,provider,account_ref,object_key,upload_id,confirmed_offset,parts_json,checksum_kind,checksum_value,state,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,unixepoch())
 ON CONFLICT(task_id) DO UPDATE SET provider=excluded.provider,account_ref=excluded.account_ref,object_key=excluded.object_key,
 upload_id=excluded.upload_id,confirmed_offset=excluded.confirmed_offset,parts_json=excluded.parts_json,
 checksum_kind=excluded.checksum_kind,checksum_value=excluded.checksum_value,state=excluded.state,updated_at=unixepoch()`,
			v.TaskID, v.Provider, v.AccountRef, v.ObjectKey, v.UploadID, v.ConfirmedOffset, v.PartsJSON, v.ChecksumKind, v.ChecksumValue, v.State)
	})
}

// DeleteRemoteObject 删除失败且不再需要恢复的远端对象记录。
func (s *Store) DeleteRemoteObject(ctx context.Context, taskID int64) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.exec("DELETE FROM remote_objects WHERE task_id=?", taskID) })
}

// ListProxyFailoverEvents 返回最近代理切换事件。
func (s *Store) ListProxyFailoverEvents(limit int) ([]ProxyFailoverEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return list[ProxyFailoverEvent](s.queries, "SELECT * FROM proxy_failover_events ORDER BY id DESC LIMIT ?", limit)
}

// AddProxyFailoverEvent 记录一次切换尝试。
func (s *Store) AddProxyFailoverEvent(ctx context.Context, v ProxyFailoverEvent) error {
	if v.CreatedAt == 0 {
		v.CreatedAt = time.Now().Unix()
	}
	return s.Write(ctx, func(tx *Tx) error {
		return tx.exec("INSERT INTO proxy_failover_events(from_node_id,to_node_id,reason,created_at) VALUES(?,?,?,?)", v.FromNodeID, v.ToNodeID, v.Reason, v.CreatedAt)
	})
}

// AddNodeSample 写入代理探测样本。
func (s *Store) AddNodeSample(ctx context.Context, v NodeSample) error {
	if v.At == 0 {
		v.At = time.Now().Unix()
	}
	return s.Write(ctx, func(tx *Tx) error {
		return tx.exec("INSERT INTO node_samples(node_id,config_rev,at,ok,rtt_ms,probe_bps,observed_bps,bytes) VALUES(?,?,?,?,?,?,?,?)",
			v.NodeID, v.ConfigRev, v.At, boolToInt(v.OK), v.RTTMS, v.ProbeBPS, v.ObservedBPS, v.Bytes)
	})
}

// ListNodeSamplesSince 读取指定配置版本在时间窗内的样本。
func (s *Store) ListNodeSamplesSince(configRev, since int64) ([]NodeSample, error) {
	return list[NodeSample](s.queries, "SELECT * FROM node_samples WHERE config_rev=? AND at>=? ORDER BY at DESC,id DESC", configRev, since)
}

// SumNodeSampleBytesSince 统计某时间点之后的探针流量消耗。
func (s *Store) SumNodeSampleBytesSince(since int64) (int64, error) {
	return get[int64](s.queries, "SELECT COALESCE(sum(bytes),0) FROM node_samples WHERE at>=?", since)
}

// AssetCheckSummary 按最新一次结果汇总各状态数量。
func (s *Store) AssetCheckSummary() (map[string]int64, error) {
	rows, err := list[struct {
		State string `db:"state"`
		Cnt   int64  `db:"cnt"`
	}](s.queries, `SELECT state,count(*) AS cnt FROM asset_checks ac WHERE ac.id=(SELECT max(id) FROM asset_checks x WHERE x.asset_id=ac.asset_id) GROUP BY state`)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.State] = r.Cnt
	}
	return out, nil
}

// ListAssetChecksPage 分页读取完整性检查结果，可按状态过滤。
func (s *Store) ListAssetChecksPage(state string, limit, offset int) ([]AssetCheck, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	where := ""
	var args []any
	if state != "" {
		where = " WHERE state=?"
		args = append(args, state)
	}
	total, err := get[int](s.queries, "SELECT count(*) FROM asset_checks"+where, args...)
	if err != nil {
		return nil, 0, err
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	items, err := list[AssetCheck](s.queries, "SELECT * FROM asset_checks"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", pageArgs...)
	return items, total, err
}

// SaveAssetCheck 记录一次检查结果，绝不修改资产原摘要。
func (s *Store) SaveAssetCheck(ctx context.Context, v AssetCheck) error {
	if v.CheckedAt == 0 {
		v.CheckedAt = time.Now().Unix()
	}
	if v.Mode == "" {
		v.Mode = "quick"
	}
	return s.Write(ctx, func(tx *Tx) error {
		return tx.exec(`INSERT INTO asset_checks(asset_id,version,run_id,mode,state,checked_at,observed_size,observed_sha256,reason)
 VALUES(?,?,?,?,?,?,?,?,?)`, v.AssetID, v.Version, v.RunID, v.Mode, v.State, v.CheckedAt, v.ObservedSize, v.ObservedSHA256, v.Reason)
	})
}

// ListRepairs 分页读取补档记录。
func (s *Store) ListRepairs(limit, offset int) ([]Repair, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	total, err := get[int](s.queries, "SELECT count(*) FROM repairs")
	if err != nil {
		return nil, 0, err
	}
	items, err := list[Repair](s.queries, "SELECT * FROM repairs ORDER BY id DESC LIMIT ? OFFSET ?", limit, offset)
	return items, total, err
}

// ActiveRepair 查找某资产当前仍活跃的补档记录。
func (tx *Tx) ActiveRepair(assetID int64) (Repair, error) {
	return get[Repair](tx.queries, "SELECT * FROM repairs WHERE asset_id=? AND state IN ('pending','running','waiting') ORDER BY id DESC LIMIT 1", assetID)
}

// InsertRepair 创建补档记录。
func (tx *Tx) InsertRepair(v *Repair) error {
	if v.State == "" {
		v.State = "pending"
	}
	if v.Generation <= 0 {
		v.Generation = 1
	}
	res, err := tx.db.Exec(`INSERT INTO repairs(asset_id,expected_sha256,generation,task_id,state,attempt,next_at,reason,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,unixepoch(),unixepoch())`, v.AssetID, v.ExpectedSHA256, v.Generation, v.TaskID, v.State, v.Attempt, v.NextAt, v.Reason)
	if err != nil {
		return err
	}
	if v.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	return tx.db.Get(&v.UpdatedAt, "SELECT updated_at FROM repairs WHERE id=?", v.ID)
}

// UpdateRepairState 更新补档状态。
func (tx *Tx) UpdateRepairState(id int64, state, reason string, taskID, nextAt int64) error {
	return tx.exec("UPDATE repairs SET state=?,reason=?,task_id=CASE WHEN ?>0 THEN ? ELSE task_id END,next_at=?,updated_at=unixepoch() WHERE id=?",
		state, reason, taskID, taskID, nextAt, id)
}

// RepairCountToday 统计当天已经创建的补档数量以执行每日上限。
func (tx *Tx) RepairCountToday(dayStart int64) (int64, error) {
	return get[int64](tx.queries, "SELECT count(*) FROM repairs WHERE created_at>=?", dayStart)
}

// RequeueRepairSource 从已完成任务构造一条强制覆盖重下任务，并返回新任务编号。
func (tx *Tx) RequeueRepairSource(accountID int64, peerKey string, msgID int64, fileName string, fileSize int64, tgUID, expectedSHA string) (int64, error) {
	var excluded int
	if err := tx.db.Get(&excluded, `SELECT count(*) FROM retention_exclusions WHERE account_id=? AND peer_key=? AND msg_id=?`, accountID, peerKey, msgID); err != nil {
		return 0, err
	}
	if excluded > 0 {
		return 0, errors.New("资产已加入主动清理排除，禁止自动补档")
	}
	var src Source
	if err := tx.db.Get(&src, "SELECT * FROM sources WHERE account_id=? AND peer_key=? AND deleted=0 ORDER BY id DESC LIMIT 1", accountID, peerKey); err != nil {
		return 0, err
	}
	if fileName == "" {
		fileName = "video.mp4"
	}
	if fileSize <= 0 {
		return 0, errors.New("缺少原文件大小，无法补档")
	}
	base, err := get[Task](tx.queries, `SELECT * FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=? AND status='completed' ORDER BY id DESC LIMIT 1`, accountID, peerKey, msgID)
	origID := int64(0)
	if errors.Is(err, sql.ErrNoRows) {
		base = Task{AccountID: accountID, SourceID: src.ID, PeerKey: peerKey, MsgID: msgID, TGFileUniqueID: tgUID, FileName: fileName, FileSize: fileSize}
	} else if err != nil {
		return 0, err
	} else {
		origID = base.ID
	}
	base.ID = 0
	base.SourceID = src.ID
	base.AccountID = accountID
	base.PeerKey = peerKey
	base.MsgID = msgID
	if base.FileName == "" {
		base.FileName = fileName
	}
	if base.FileSize <= 0 {
		base.FileSize = fileSize
	}
	if base.TGFileUniqueID == "" {
		base.TGFileUniqueID = tgUID
	}
	base.Status = ""
	base.PauseReason = "none"
	base.RetryCount = 0
	base.StallRetryCount = 0
	base.ErrorCode = ""
	base.ErrorMsg = ""
	base.CompletedAt = nil
	base.FinalPath = ""
	base.IntendedFinalPath = ""
	base.StagingPath = ""
	base.PublishState = ""
	base.DownloadVerifiedAt = nil
	base.VerifiedSHA256 = ""
	base.VerifiedSize = 0
	base.DownloadedBytes = 0
	base.NFOGenerated = false
	base.PosterGenerated = false
	base.AssetWarning = ""
	base.SupersededByTaskID = nil
	base.ManualRank = 0
	base.BoundDriveID = nil
	base.PoolID = 0
	base.ScanJobID = nil
	base.BatchID = nil
	base.AttemptID = 0
	base.RedownloadStrategy = "overwrite"
	if origID > 0 {
		rid := origID
		base.ReplacesTaskID = &rid
	} else {
		base.ReplacesTaskID = nil
	}
	return tx.EnqueueOrRetryTx(EnqueueRequest{Task: base, ForceRedownload: true, AllowCrossChannelDup: true})
}

// ListRecoveryStates 返回全部异常恢复状态。
func (s *Store) ListRecoveryStates() ([]RecoveryState, error) {
	return list[RecoveryState](s.queries, "SELECT * FROM recovery_state ORDER BY scope,resource_id")
}

// GetRecoveryState 读取单个恢复状态。
func (s *Store) GetRecoveryState(scope, resourceID string) (RecoveryState, error) {
	return get[RecoveryState](s.queries, "SELECT * FROM recovery_state WHERE scope=? AND resource_id=?", scope, resourceID)
}

// SaveRecoveryState 写入恢复状态与退避时间。
func (s *Store) SaveRecoveryState(ctx context.Context, v RecoveryState) error {
	if v.Revision <= 0 {
		v.Revision = 1
	}
	return s.Write(ctx, func(tx *Tx) error {
		return tx.exec(`INSERT INTO recovery_state(scope,resource_id,reason,attempt,next_at,last_ok,consecutive_ok,revision,detail)
 VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(scope,resource_id) DO UPDATE SET reason=excluded.reason,attempt=excluded.attempt,next_at=excluded.next_at,
 last_ok=excluded.last_ok,consecutive_ok=excluded.consecutive_ok,revision=recovery_state.revision+1,detail=excluded.detail`,
			v.Scope, v.ResourceID, v.Reason, v.Attempt, v.NextAt, v.LastOK, v.ConsecutiveOK, v.Revision, v.Detail)
	})
}

// CountBlockedRecoveryTasks 统计等待网络或存储恢复的暂停任务。
func (s *Store) CountBlockedRecoveryTasks() (int, error) {
	return get[int](s.queries, `SELECT count(*) FROM download_tasks WHERE status='paused' AND pause_reason IN ('network_error','storage_unavailable','disk_low')`)
}

// ResumeRecoveryTasks 只恢复指定系统原因且账号、来源仍有效的暂停任务。
func (s *Store) ResumeRecoveryTasks(ctx context.Context, reason string, accountID int64) (int, error) {
	switch reason {
	case "network_error", "storage_unavailable", "disk_low":
	default:
		return 0, errors.New("不允许按该原因自动恢复任务")
	}
	n := 0
	err := s.Write(ctx, func(tx *Tx) error {
		rows, err := list[Task](tx.queries, `SELECT download_tasks.* FROM download_tasks JOIN sources ON sources.id=download_tasks.source_id
 WHERE download_tasks.status='paused' AND download_tasks.pause_reason=? AND sources.deleted=0 AND sources.enabled=1
 AND sources.account_id=download_tasks.account_id AND (?=0 OR download_tasks.account_id=?) ORDER BY download_tasks.id`, reason, accountID, accountID)
		if err != nil {
			return err
		}
		for _, a := range rows {
			if a.PauseReason == "user" || a.PauseReason == "auth_expired" || a.PauseReason == "account_mismatch" {
				continue
			}
			if err := tx.ResumeTask(a.Fence(), reason); err != nil {
				if errors.Is(err, ErrStale) {
					continue
				}
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}
