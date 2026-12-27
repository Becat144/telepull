package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const (
	retentionPolicyKey  = "retention_policy_v1"
	defaultTrashDirName = ".tgdl_trash"
)

// retentionPolicyConfig 对应 #38 自动清理策略。
type retentionPolicyConfig struct {
	Enabled        bool    `json:"enabled"`
	MaxAgeDays     int64   `json:"max_age_days"`
	MaxTotalGB     float64 `json:"max_total_gb"`
	MinKeepCount   int64   `json:"min_keep_count"`
	TrashDir       string  `json:"trash_dir"`
	PurgeGraceDays int64   `json:"purge_grace_days"`
}

func defaultRetentionPolicy() retentionPolicyConfig {
	return retentionPolicyConfig{MaxAgeDays: 90, PurgeGraceDays: 7}
}

func (s *Server) loadRetentionPolicy() (retentionPolicyConfig, error) {
	return loadRetentionPolicyFromDB(s.db)
}

func loadRetentionPolicyFromDB(db *store.Store) (retentionPolicyConfig, error) {
	policy := defaultRetentionPolicy()
	if err := db.AppSettingJSON(retentionPolicyKey, &policy); err != nil {
		return policy, err
	}
	if policy.PurgeGraceDays < 1 {
		policy.PurgeGraceDays = 7
	}
	return policy, nil
}

// poolMeta 保存表结构无法承载的池级配置。
type poolMeta struct {
	MinFreeMB int64 `json:"min_free_mb"`
}

type poolMemberInput struct {
	Path         string `json:"path"`
	Root         string `json:"root"`
	Subdir       string `json:"subdir"`
	Weight       int64  `json:"weight"`
	ReserveBytes int64  `json:"reserve_bytes"`
}

type poolInput struct {
	ID        int64             `json:"id"`
	Name      string            `json:"name"`
	Enabled   bool              `json:"enabled"`
	Strategy  string            `json:"strategy"`
	MinFreeMB int64             `json:"min_free_mb"`
	Members   []poolMemberInput `json:"members"`
}

func normalizePoolStrategy(strategy string) (string, error) {
	switch strategy {
	case "", "ordered":
		return "ordered", nil
	case "max_free", "most_free":
		return "max_free", nil
	case "round_robin":
		return "round_robin", nil
	case "weighted":
		return "weighted", nil
	default:
		return "", errors.New("不支持的存储池分配策略")
	}
}

// poolMemberView 输出成员目录及其实时容量信息。
func poolMemberView(m store.PoolMember, minFreeBytes int64, fileSize int64) M {
	view := M{
		"id": m.ID, "pool_id": m.PoolID, "path": m.RootPath, "root": m.RootPath,
		"subdir": m.Subdir, "weight": m.Weight, "priority_order": m.PriorityOrder,
		"reserve_bytes": m.ReserveBytes, "mount_fingerprint": m.MountFingerprint,
	}
	fsid, free, total, err := capacity(m.RootPath)
	if err != nil {
		view["online"] = false
		view["reason"] = "目录不可访问"
		return view
	}
	usable := int64(free) - m.ReserveBytes - minFreeBytes
	if usable < 0 {
		usable = 0
	}
	view["online"] = true
	view["fsid"] = fsid
	view["free_bytes"] = int64(free)
	view["total_bytes"] = int64(total)
	view["available_bytes"] = int64(free)
	view["reserved_bytes"] = m.ReserveBytes
	view["usable_bytes"] = usable
	view["eligible"] = usable >= fileSize
	if usable < fileSize {
		view["reason"] = "可用空间不足（含安全预留）"
	}
	return view
}

func poolBundleView(b store.PoolBundle) M {
	var meta poolMeta
	_ = json.Unmarshal([]byte(b.Meta), &meta)
	members := make([]M, 0, len(b.Members))
	for _, m := range b.Members {
		members = append(members, poolMemberView(m, meta.MinFreeMB<<20, 0))
	}
	return M{
		"id": b.Pool.ID, "name": b.Pool.Name, "enabled": b.Pool.Enabled,
		"strategy": b.Pool.Strategy, "min_free_mb": meta.MinFreeMB,
		"min_free_bytes": meta.MinFreeMB << 20, "members": members,
		"updated_at": b.Pool.UpdatedAt,
	}
}

func (s *Server) getStoragePools(w http.ResponseWriter, r *http.Request) {
	bundles, err := s.db.ListPoolBundles()
	if err != nil {
		fail(w, 400, err)
		return
	}
	items := make([]M, 0, len(bundles))
	for _, b := range bundles {
		items = append(items, poolBundleView(b))
	}
	respond(w, M{"items": items}, nil)
}

func (s *Server) putStoragePools(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pools []poolInput `json:"pools"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	bundles := make([]store.PoolBundle, 0, len(req.Pools))
	names := map[string]bool{}
	for _, in := range req.Pools {
		name := strings.TrimSpace(in.Name)
		if name == "" {
			fail(w, 400, errors.New("存储池名称不能为空"))
			return
		}
		if names[name] {
			fail(w, 400, errors.New("存储池名称重复"))
			return
		}
		names[name] = true
		strategy, err := normalizePoolStrategy(in.Strategy)
		if err != nil {
			fail(w, 400, err)
			return
		}
		if in.MinFreeMB < 0 {
			fail(w, 400, errors.New("池级最小剩余空间不能为负"))
			return
		}
		if len(in.Members) == 0 {
			fail(w, 400, errors.New("存储池至少需要一个成员目录"))
			return
		}
		bundle := store.PoolBundle{
			Pool: store.StoragePool{ID: in.ID, Name: name, Strategy: strategy, Enabled: in.Enabled},
			Meta: mustJSON(poolMeta{MinFreeMB: in.MinFreeMB}),
		}
		seen := map[string]bool{}
		for _, m := range in.Members {
			raw := strings.TrimSpace(m.Path)
			if raw == "" {
				raw = strings.TrimSpace(m.Root)
			}
			if raw == "" {
				fail(w, 400, errors.New("成员目录路径不能为空"))
				return
			}
			real, err := config.ValidateAllowedPath(raw, s.allowedRoots())
			if err != nil {
				fail(w, 400, err)
				return
			}
			if seen[real] {
				fail(w, 400, errors.New("同一存储池内成员目录重复"))
				return
			}
			seen[real] = true
			subdir := strings.TrimSpace(m.Subdir)
			if subdir != "" && (!filepath.IsLocal(subdir) || filepath.IsAbs(subdir)) {
				fail(w, 400, errors.New("成员子目录必须是相对路径"))
				return
			}
			reserve := m.ReserveBytes
			if reserve < 0 {
				reserve = 0
			}
			weight := m.Weight
			if weight <= 0 {
				weight = 1
			}
			bundle.Members = append(bundle.Members, store.PoolMember{RootPath: real, Subdir: subdir, ReserveBytes: reserve, Weight: weight})
		}
		bundles = append(bundles, bundle)
	}
	saved, err := s.db.SavePoolBundles(r.Context(), bundles, nil)
	if err != nil {
		fail(w, 400, err)
		return
	}
	items := make([]M, 0, len(saved))
	for _, b := range saved {
		items = append(items, poolBundleView(b))
	}
	respond(w, M{"items": items}, nil)
}

func (s *Server) previewStoragePool(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PoolID   int64 `json:"pool_id"`
		FileSize int64 `json:"file_size"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.FileSize < 0 {
		fail(w, 400, errors.New("模拟文件大小不能为负"))
		return
	}
	bundles, err := s.db.ListPoolBundles()
	if err != nil {
		fail(w, 400, err)
		return
	}
	var chosen *store.PoolBundle
	for i := range bundles {
		if req.PoolID > 0 && bundles[i].Pool.ID != req.PoolID {
			continue
		}
		if req.PoolID == 0 && !bundles[i].Pool.Enabled {
			continue
		}
		chosen = &bundles[i]
		break
	}
	if chosen == nil {
		fail(w, 404, errors.New("未找到指定的存储池"))
		return
	}
	var meta poolMeta
	_ = json.Unmarshal([]byte(chosen.Meta), &meta)
	minFree := meta.MinFreeMB << 20
	members := make([]M, 0, len(chosen.Members))
	selectedIdx := -1
	bestUsable := int64(-1)
	for i, m := range chosen.Members {
		view := poolMemberView(m, minFree, req.FileSize)
		if online, _ := view["online"].(bool); online {
			usable, _ := view["usable_bytes"].(int64)
			if usable >= req.FileSize {
				switch chosen.Pool.Strategy {
				case "max_free":
					if usable > bestUsable {
						bestUsable, selectedIdx = usable, i
					}
				default:
					if selectedIdx < 0 {
						selectedIdx = i
					}
				}
			}
		}
		members = append(members, view)
	}
	var selected any
	if selectedIdx >= 0 {
		members[selectedIdx]["selected"] = true
		selected = members[selectedIdx]
	}
	respond(w, M{"selected_member": selected, "members": members, "pool_id": chosen.Pool.ID, "strategy": chosen.Pool.Strategy}, nil)
}

func (s *Server) getRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	policy, err := s.loadRetentionPolicy()
	respond(w, policy, err)
}

func (s *Server) putRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	var policy retentionPolicyConfig
	if err := decode(r, &policy); err != nil {
		fail(w, 400, err)
		return
	}
	if policy.MaxAgeDays < 0 || policy.MaxTotalGB < 0 || policy.MinKeepCount < 0 {
		fail(w, 400, errors.New("清理策略参数不能为负"))
		return
	}
	if policy.PurgeGraceDays < 1 {
		policy.PurgeGraceDays = 1
	}
	policy.TrashDir = strings.TrimSpace(policy.TrashDir)
	if policy.Enabled && policy.TrashDir == "" {
		fail(w, 400, errors.New("启用自动清理前必须设置回收站目录"))
		return
	}
	if policy.TrashDir != "" {
		real, err := config.ValidateAllowedPath(policy.TrashDir, s.allowedRoots())
		if err != nil {
			fail(w, 400, err)
			return
		}
		policy.TrashDir = real
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: retentionPolicyKey, Value: mustJSON(policy)})
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, policy, nil)
}

// retentionGuard 返回空串表示可回收，否则给出跳过原因。
func (s *Server) retentionGuard(a store.Asset) string {
	switch {
	case a.Kind == "external":
		return "外部导入资产不参与自动清理"
	case a.Protected:
		return "资产已受保护"
	case a.Favorite:
		return "资产已收藏"
	case a.State == "trashed":
		return "资产已在回收站"
	case a.FinalPath == "" || drive.IsRemote(a.FinalPath):
		return "资产无本地文件"
	case IsAssetStreaming(a.ID):
		return "资产正在播放"
	}
	excluded, err := s.db.HasRetentionExclusion(a.AccountID, a.PeerKey, a.MsgID)
	if err == nil && excluded {
		return "消息已加入清理排除"
	}
	return ""
}

type retentionCandidate struct {
	AssetID  int64  `json:"asset_id"`
	FileName string `json:"file_name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Reason   string `json:"reason"`
}

func (s *Server) createRetentionPlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceID int64 `json:"source_id"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	policy, err := s.loadRetentionPolicy()
	if err != nil {
		fail(w, 400, err)
		return
	}
	assets, err := s.db.ListRetentionAssets(req.SourceID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	account := s.extAccountID()
	now := time.Now().Unix()
	// 先按来源统计可保留总量与保底数量，再挑选超龄与超额候选。
	type srcStat struct {
		total int64
		count int64
	}
	stats := map[int64]*srcStat{}
	eligible := make([]store.Asset, 0, len(assets))
	for _, a := range assets {
		if a.AccountID != account || s.retentionGuard(a) != "" {
			continue
		}
		eligible = append(eligible, a)
		st := stats[a.SourceID]
		if st == nil {
			st = &srcStat{}
			stats[a.SourceID] = st
		}
		st.total += a.Size
		st.count++
	}
	candidates := map[int64]retentionCandidate{}
	addCandidate := func(a store.Asset, reason string) {
		if _, ok := candidates[a.ID]; ok {
			return
		}
		candidates[a.ID] = retentionCandidate{AssetID: a.ID, FileName: filepath.Base(a.FinalPath), Path: a.FinalPath, Size: a.Size, Reason: reason}
	}
	// max_age_days：入库超龄即候选，但不突破每个来源的保底保留数量。
	remain := map[int64]int64{}
	for sid, st := range stats {
		remain[sid] = st.count
	}
	if policy.MaxAgeDays > 0 {
		cutoff := now - policy.MaxAgeDays*86400
		for _, a := range eligible {
			if a.CreatedAt >= cutoff {
				continue
			}
			if remain[a.SourceID] <= policy.MinKeepCount {
				continue
			}
			addCandidate(a, "超过保留天数")
			remain[a.SourceID]--
		}
	}
	// max_total_gb：超出容量上限时从最旧文件开始回收。
	if policy.MaxTotalGB > 0 {
		capBytes := int64(policy.MaxTotalGB * (1 << 30))
		for sid, st := range stats {
			excess := st.total - capBytes
			if excess <= 0 {
				continue
			}
			for _, a := range eligible {
				if excess <= 0 {
					break
				}
				if a.SourceID != sid {
					continue
				}
				if _, ok := candidates[a.ID]; ok {
					excess -= a.Size
					continue
				}
				if remain[sid] <= policy.MinKeepCount {
					break
				}
				addCandidate(a, "超出容量上限")
				remain[sid]--
				excess -= a.Size
			}
		}
	}
	ordered := make([]retentionCandidate, 0, len(candidates))
	var totalBytes int64
	for _, a := range eligible {
		if c, ok := candidates[a.ID]; ok {
			ordered = append(ordered, c)
			totalBytes += c.Size
		}
	}
	plan := store.Plan{AccountID: account, Kind: "retention", PayloadJSON: mustJSON(M{"source_id": req.SourceID})}
	items := make([]store.PlanItem, 0, len(ordered))
	for _, c := range ordered {
		items = append(items, store.PlanItem{ItemKey: strconv.FormatInt(c.AssetID, 10), Decision: "candidate", Selected: true, PayloadJSON: mustJSON(c)})
	}
	if err := s.db.CreatePlan(r.Context(), &plan, items); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"plan_id": plan.ID, "revision": plan.Revision, "candidates": ordered, "total_bytes": totalBytes}, nil)
}

// trashDirForAsset 选择与资产同卷的回收目录；策略目录跨卷时回退到资产所在授权根目录下的默认回收站。
func (s *Server) trashDirForAsset(policy retentionPolicyConfig, assetPath string) (string, error) {
	fsid, _, _, err := capacity(filepath.Dir(assetPath))
	if err != nil {
		return "", fmt.Errorf("无法读取资产所在卷：%w", err)
	}
	if policy.TrashDir != "" {
		if tf, _, _, te := capacity(policy.TrashDir); te == nil && tf == fsid {
			return policy.TrashDir, nil
		}
	}
	for _, root := range s.allowedRoots() {
		real, err := config.ValidateAllowedPath(root, s.allowedRoots())
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(real, assetPath)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		dir := filepath.Join(real, defaultTrashDirName)
		if tf, _, _, te := capacity(dir); te == nil && tf == fsid {
			return dir, nil
		}
		if _, _, _, de := capacity(real); de == nil {
			return dir, nil
		}
	}
	return "", errors.New("未找到与资产同卷的授权回收目录")
}

// uniquePath 在目标已存在时追加序号，避免覆盖。
func uniquePath(target string) string {
	if _, err := os.Lstat(target); err != nil {
		return target
	}
	ext := filepath.Ext(target)
	base := strings.TrimSuffix(target, ext)
	for i := 1; i < 10000; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := os.Lstat(candidate); err != nil {
			return candidate
		}
	}
	return fmt.Sprintf("%s (%d)%s", base, time.Now().UnixNano(), ext)
}

func (s *Server) commitRetentionPlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RequestID string  `json:"request_id"`
		Revision  int64   `json:"revision"`
		AssetIDs  []int64 `json:"asset_ids"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	planID := r.PathValue("id")
	plan, err := s.db.GetPlan(planID)
	if err != nil || plan.Kind != "retention" || plan.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("计划不存在"))
		return
	}
	items, err := s.db.ListPlanItems(planID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	policy, err := s.loadRetentionPolicy()
	if err != nil {
		fail(w, 400, err)
		return
	}
	selected := map[int64]bool{}
	for _, id := range req.AssetIDs {
		selected[id] = true
	}
	resp, err := s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: s.extAccountID(), Kind: "retention", RequestID: req.RequestID,
		RequestHash: hashRequestOrPanic(req), PlanID: planID, Revision: req.Revision,
	}, func(tx *store.Tx) (any, error) {
		trashed, excluded, skipped := 0, 0, 0
		now := time.Now().Unix()
		for _, item := range items {
			var cand retentionCandidate
			if json.Unmarshal([]byte(item.PayloadJSON), &cand) != nil {
				skipped++
				continue
			}
			if len(selected) > 0 && !selected[cand.AssetID] {
				skipped++
				continue
			}
			asset, err := tx.Asset(cand.AssetID)
			if err != nil || asset.AccountID != plan.AccountID {
				skipped++
				continue
			}
			if reason := s.retentionGuard(asset); reason != "" {
				skipped++
				continue
			}
			trashDir, err := s.trashDirForAsset(policy, asset.FinalPath)
			if err != nil {
				skipped++
				continue
			}
			if err := os.MkdirAll(trashDir, 0o755); err != nil {
				skipped++
				continue
			}
			trashPath := uniquePath(filepath.Join(trashDir, filepath.Base(asset.FinalPath)))
			// 先写排除项与待对账记录，再移动文件；任一步失败整体回滚，文件保持原位。
			if asset.PeerKey != "" && asset.MsgID > 0 {
				if err := tx.UpsertRetentionExclusion(store.RetentionExclusion{
					AccountID: asset.AccountID, PeerKey: asset.PeerKey, MsgID: asset.MsgID, Reason: "主动移入回收站",
				}); err != nil {
					return nil, err
				}
				excluded++
			}
			entry := store.TrashEntry{
				AccountID: asset.AccountID, AssetID: asset.ID, PeerKey: asset.PeerKey, MsgID: asset.MsgID,
				OriginalPath: asset.FinalPath, TrashPath: trashPath, Size: asset.Size,
				Reason: cand.Reason, PurgeAfter: now + policy.PurgeGraceDays*86400, State: "pending",
			}
			if err := tx.InsertTrashEntry(&entry); err != nil {
				return nil, err
			}
			if err := os.Rename(asset.FinalPath, trashPath); err != nil {
				return nil, fmt.Errorf("移动文件到回收站失败：%w", err)
			}
			info, err := os.Lstat(trashPath)
			var mtimeNS, device, inode int64
			if err == nil {
				mtimeNS = info.ModTime().UnixNano()
				if ident, ie := store.IdentifyFile(trashPath); ie == nil {
					device, inode = ident.Device, ident.Inode
				}
			}
			if err := tx.MarkAssetState(asset.ID, "trashed", trashPath, asset.Size, mtimeNS, device, inode); err != nil {
				return nil, err
			}
			entry.State = "trashed"
			if err := tx.UpdateTrashEntry(entry); err != nil {
				return nil, err
			}
			trashed++
		}
		return M{"trashed": trashed, "excluded": excluded, "skipped": skipped}, nil
	})
	switch {
	case errors.Is(err, store.ErrPlanExpired), errors.Is(err, sql.ErrNoRows):
		fail(w, 410, store.ErrPlanExpired)
		return
	case errors.Is(err, store.ErrPlanConflict), errors.Is(err, store.ErrPlanRevision):
		fail(w, 409, err)
		return
	case err != nil:
		fail(w, 400, err)
		return
	}
	respondRaw(w, resp)
}

func trashEntryView(e store.TrashEntry) M {
	return M{
		"id": e.ID, "asset_id": e.AssetID, "original_path": e.OriginalPath, "trash_path": e.TrashPath,
		"reason": e.Reason, "size": e.Size, "file_name": filepath.Base(e.OriginalPath),
		"created_at": e.CreatedAt, "purge_after": e.PurgeAfter, "state": e.State,
	}
}

func (s *Server) listTrashEntries(w http.ResponseWriter, r *http.Request) {
	entries, err := s.db.ListTrashEntries()
	if err != nil {
		fail(w, 400, err)
		return
	}
	items := make([]M, 0, len(entries))
	for _, e := range entries {
		if e.AccountID != s.extAccountID() {
			continue
		}
		items = append(items, trashEntryView(e))
	}
	respond(w, M{"items": items, "total": len(items)}, nil)
}

func (s *Server) restoreTrashEntry(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		fail(w, 400, errors.New("回收条目编号无效"))
		return
	}
	var req struct {
		KeepBoth bool `json:"keep_both"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	entry, err := s.db.GetTrashEntry(id)
	if err != nil || entry.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("回收条目不存在"))
		return
	}
	if entry.State != "pending" && entry.State != "trashed" {
		fail(w, 409, errors.New("条目已恢复或已清除"))
		return
	}
	if _, err := os.Lstat(entry.TrashPath); err != nil {
		fail(w, 409, errors.New("回收站文件已丢失，无法恢复"))
		return
	}
	target := entry.OriginalPath
	if _, err := config.ValidateAllowedPath(target, s.allowedRoots()); err != nil {
		fail(w, 400, errors.New("原路径已不在授权目录内，无法恢复"))
		return
	}
	if req.KeepBoth {
		target = uniquePath(target)
	} else if _, err := os.Lstat(target); err == nil {
		target = uniquePath(target)
	}
	if _, err := s.mkdirAllAllowed(filepath.Dir(target), 0o755); err != nil {
		fail(w, 400, err)
		return
	}
	if err := os.Rename(entry.TrashPath, target); err != nil {
		fail(w, 400, fmt.Errorf("恢复文件失败：%w", err))
		return
	}
	var mtimeNS, device, inode, size int64
	if info, err := os.Lstat(target); err == nil {
		size = info.Size()
		mtimeNS = info.ModTime().UnixNano()
		if ident, ie := store.IdentifyFile(target); ie == nil {
			device, inode = ident.Device, ident.Inode
		}
	}
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		if entry.PeerKey != "" && entry.MsgID > 0 {
			if err := tx.DeleteRetentionExclusion(entry.AccountID, entry.PeerKey, entry.MsgID); err != nil {
				return err
			}
		}
		if entry.AssetID > 0 {
			if err := tx.MarkAssetState(entry.AssetID, "healthy", target, size, mtimeNS, device, inode); err != nil {
				return err
			}
		}
		entry.State = "restored"
		entry.OriginalPath = target
		return tx.UpdateTrashEntry(entry)
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true, "restored_path": target}, nil)
}

func (s *Server) purgeTrashEntries(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	entries, err := s.db.ListTrashEntries()
	if err != nil {
		fail(w, 400, err)
		return
	}
	selected := map[int64]bool{}
	for _, id := range req.IDs {
		selected[id] = true
	}
	now := time.Now().Unix()
	purged, freed := 0, int64(0)
	for _, entry := range entries {
		if entry.AccountID != s.extAccountID() {
			continue
		}
		if len(selected) > 0 {
			if !selected[entry.ID] {
				continue
			}
		} else if entry.PurgeAfter > now {
			// 未指定编号时仅清理已过宽限期的条目。
			continue
		}
		size := int64(0)
		if info, err := os.Lstat(entry.TrashPath); err == nil {
			size = info.Size()
			if err := os.Remove(entry.TrashPath); err != nil {
				continue
			}
		}
		err := s.db.Write(r.Context(), func(tx *store.Tx) error {
			entry.State = "purged"
			return tx.UpdateTrashEntry(entry)
		})
		if err != nil {
			fail(w, 400, err)
			return
		}
		purged++
		freed += size
	}
	respond(w, M{"purged": purged, "freed_bytes": freed}, nil)
}

// libraryImportItem 是 #39 存量导入的单个预览文件。
type libraryImportItem struct {
	Path           string `json:"path"`
	RootID         string `json:"root_id"`
	RelativePath   string `json:"relative_path"`
	FileName       string `json:"file_name"`
	Size           int64  `json:"size"`
	AlreadyIndexed bool   `json:"already_indexed"`
}

var libraryVideoExts = map[string]bool{
	".mp4": true, ".mkv": true, ".mov": true, ".ts": true, ".m4v": true, ".avi": true,
	".wmv": true, ".flv": true, ".webm": true, ".mpg": true, ".mpeg": true, ".m2ts": true, ".rmvb": true, ".rm": true, ".vob": true, ".3gp": true,
}

// librarySkipFile 过滤隐藏文件、临时下载文件与非视频文件。
func librarySkipFile(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(name, ".") {
		return true
	}
	for _, suffix := range []string{".part", ".tmp", ".downloading", ".crdownload", ".!qb", ".td", ".cfg"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return !libraryVideoExts[filepath.Ext(lower)]
}

func (s *Server) createLibraryImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RootDir string `json:"root_dir"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	rootDir, err := config.ValidateAllowedPath(strings.TrimSpace(req.RootDir), s.allowedRoots())
	if err != nil {
		fail(w, 400, err)
		return
	}
	info, err := os.Stat(rootDir)
	if err != nil || !info.IsDir() {
		fail(w, 400, errors.New("导入根路径必须是已存在的目录"))
		return
	}
	const maxFiles = 5000
	items := make([]libraryImportItem, 0, 128)
	totalBytes, alreadyIndexed := int64(0), 0
	truncated := false
	walkErr := filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// 单个子目录不可读时跳过，不中断整体扫描。
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if path != rootDir && (name == defaultTrashDirName || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || librarySkipFile(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 {
			return nil
		}
		if len(items) >= maxFiles {
			truncated = true
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(rootDir, path)
		item := libraryImportItem{
			Path: path, RootID: rootDir, RelativePath: filepath.ToSlash(rel),
			FileName: d.Name(), Size: info.Size(),
		}
		if _, err := s.db.AssetByAnyPath(path); err == nil {
			item.AlreadyIndexed = true
			alreadyIndexed++
		}
		items = append(items, item)
		totalBytes += info.Size()
		return nil
	})
	if walkErr != nil {
		fail(w, 400, walkErr)
		return
	}
	plan := store.Plan{AccountID: s.extAccountID(), Kind: "library_import", PayloadJSON: mustJSON(M{"root_dir": rootDir})}
	planItems := make([]store.PlanItem, 0, len(items))
	for i, item := range items {
		planItems = append(planItems, store.PlanItem{
			ItemKey: strconv.Itoa(i + 1), Decision: "candidate", Selected: !item.AlreadyIndexed, PayloadJSON: mustJSON(item),
		})
	}
	if err := s.db.CreatePlan(r.Context(), &plan, planItems); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{
		"plan_id": plan.ID, "revision": plan.Revision, "total_found": len(items),
		"already_indexed": alreadyIndexed, "total_bytes": totalBytes, "items": items, "truncated": truncated,
	}, nil)
}

func (s *Server) commitLibraryImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RequestID string `json:"request_id"`
		Revision  int64  `json:"revision"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	planID := r.PathValue("id")
	plan, err := s.db.GetPlan(planID)
	if err != nil || plan.Kind != "library_import" || plan.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("计划不存在"))
		return
	}
	items, err := s.db.ListPlanItems(planID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	resp, err := s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: s.extAccountID(), Kind: "library_import", RequestID: req.RequestID,
		RequestHash: hashRequestOrPanic(req), PlanID: planID, Revision: req.Revision,
	}, func(tx *store.Tx) (any, error) {
		imported, skipped := 0, 0
		for _, item := range items {
			var view libraryImportItem
			if json.Unmarshal([]byte(item.PayloadJSON), &view) != nil || !item.Selected {
				skipped++
				continue
			}
			real, err := config.ValidateAllowedPath(view.Path, s.allowedRoots())
			if err != nil {
				skipped++
				continue
			}
			info, err := os.Lstat(real)
			if err != nil || !info.Mode().IsRegular() || librarySkipFile(info.Name()) {
				skipped++
				continue
			}
			ident, err := store.IdentifyFile(real)
			if err != nil {
				skipped++
				continue
			}
			asset := store.Asset{
				AccountID: s.extAccountID(), RootID: view.RootID, RelativePath: view.RelativePath,
				FinalPath: real, Size: info.Size(), MtimeNS: ident.MtimeNS, Device: ident.Device, Inode: ident.Inode,
			}
			created, err := tx.InsertExternalAsset(&asset)
			if err != nil {
				return nil, err
			}
			if created {
				imported++
			} else {
				skipped++
			}
		}
		return M{"imported": imported, "skipped": skipped}, nil
	})
	switch {
	case errors.Is(err, store.ErrPlanExpired), errors.Is(err, sql.ErrNoRows):
		fail(w, 410, store.ErrPlanExpired)
		return
	case errors.Is(err, store.ErrPlanConflict), errors.Is(err, store.ErrPlanRevision):
		fail(w, 409, err)
		return
	case err != nil:
		fail(w, 400, err)
		return
	}
	respondRaw(w, resp)
}
