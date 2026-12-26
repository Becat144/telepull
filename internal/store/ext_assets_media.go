package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// Wave 2C 资产索引、媒体探测、去重与字幕配对的查询扩展。

func (r queries) Asset(id int64) (Asset, error) {
	return get[Asset](r, "SELECT * FROM assets WHERE id=?", id)
}

func (r queries) AssetsByIDs(ids []int64) ([]Asset, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids))
	marks := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		marks = append(marks, "?")
	}
	return list[Asset](r, "SELECT * FROM assets WHERE id IN ("+strings.Join(marks, ",")+") ORDER BY id", args...)
}

// HealthyAssets 返回账号内健康本地资产，供去重分组与相似度扫描。
func (r queries) HealthyAssets(accountID int64, limit int) ([]Asset, error) {
	if limit <= 0 {
		limit = 5000
	}
	return list[Asset](r, "SELECT * FROM assets WHERE account_id=? AND state='healthy' AND final_path!='' ORDER BY id LIMIT ?", accountID, limit)
}

// SameContentAssets 查找同账号同大小同摘要的健康资产（#21 硬链接复用候选）。
func (r queries) SameContentAssets(accountID, size int64, sha string, excludeID int64) ([]Asset, error) {
	if sha == "" || size <= 0 {
		return nil, nil
	}
	return list[Asset](r, `SELECT * FROM assets WHERE account_id=? AND size=? AND sha256=? AND state='healthy' AND id!=? AND final_path!='' ORDER BY id`, accountID, size, sha, excludeID)
}

// AssetMeta 保存资产的用户标签与备注（存储在 app_settings 中，无需改动主表结构）。
type AssetMeta struct {
	Tags []string `json:"tags"`
	Note string   `json:"note"`
}

func assetMetaKey(id int64) string {
	return "asset_meta:" + itoa(id)
}

func (r queries) AssetMeta(id int64) AssetMeta {
	out := AssetMeta{Tags: []string{}}
	row, err := get[Setting](r, "SELECT * FROM app_settings WHERE key=?", assetMetaKey(id))
	if err != nil {
		return out
	}
	_ = json.Unmarshal([]byte(row.Value), &out)
	if out.Tags == nil {
		out.Tags = []string{}
	}
	return out
}

func (tx *Tx) SaveAssetMeta(id int64, meta AssetMeta) error {
	if meta.Tags == nil {
		meta.Tags = []string{}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return tx.SaveSetting(Setting{Key: assetMetaKey(id), Value: string(raw)})
}

// AssetPageFilter 描述资产列表筛选条件。
type AssetPageFilter struct {
	CreatedFrom int64
	MinSize     int64
	MaxSize     int64
	AccountID   int64
	Query       string
	Tag         string
	Favorite    *bool
	Protected   *bool
	SourceID    int64
	Kind        string
	State       string
	CursorID    int64
	Limit       int
	Offset      int
}

func (r queries) AssetPage(f AssetPageFilter) ([]Asset, int, error) {
	where := " WHERE account_id=?"
	args := []any{f.AccountID}
	metaExpr := "coalesce((SELECT value FROM app_settings WHERE key='asset_meta:'||CAST(assets.id AS TEXT)),'')"
	if f.Query != "" {
		where += " AND (instr(lower(final_path),lower(?))>0 OR instr(lower(caption),lower(?))>0 OR instr(lower(peer_key),lower(?))>0 OR CAST(msg_id AS TEXT)=? OR instr(lower(" + metaExpr + "),lower(?))>0)"
		args = append(args, f.Query, f.Query, f.Query, f.Query, f.Query)
	}
	if f.CreatedFrom > 0 {
		where += " AND created_at>=?"
		args = append(args, f.CreatedFrom)
	}
	if f.MinSize > 0 {
		where += " AND size>=?"
		args = append(args, f.MinSize)
	}
	if f.MaxSize > 0 {
		where += " AND size<?"
		args = append(args, f.MaxSize)
	}
	if f.Tag != "" {
		where += " AND (instr(lower(caption),lower(?))>0 OR instr(lower(final_path),lower(?))>0 OR instr(lower(" + metaExpr + "),lower(?))>0)"
		args = append(args, f.Tag, f.Tag, f.Tag)
	}
	if f.Favorite != nil {
		where += " AND favorite=?"
		args = append(args, boolToInt(*f.Favorite))
	}
	if f.Protected != nil {
		where += " AND protected=?"
		args = append(args, boolToInt(*f.Protected))
	}
	if f.SourceID > 0 {
		where += " AND source_id=?"
		args = append(args, f.SourceID)
	}
	if f.Kind != "" && f.Kind != "all" {
		where += " AND kind=?"
		args = append(args, f.Kind)
	}
	if f.State != "" && f.State != "all" {
		where += " AND state=?"
		args = append(args, f.State)
	}
	total, err := get[int](r, "SELECT count(*) FROM assets"+where, args...)
	if err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 {
		f.Limit = 24
	}
	order := " ORDER BY id DESC LIMIT ?"
	if f.CursorID > 0 {
		where += " AND id<?"
		args = append(args, f.CursorID)
	}
	args = append(args, f.Limit)
	if f.CursorID == 0 && f.Offset > 0 {
		order += " OFFSET ?"
		args = append(args, f.Offset)
	}
	items, err := list[Asset](r, "SELECT * FROM assets"+where+order, args...)
	return items, total, err
}

// UpsertAsset 按 (account_id, final_path) 建立或刷新资产；文件身份变化时递增版本使旧探测失效。
func (tx *Tx) UpsertAsset(v *Asset) error {
	if v.Kind == "" {
		v.Kind = "telegram"
	}
	if v.State == "" {
		v.State = "healthy"
	}
	return tx.saveID(&v.ID, `INSERT INTO assets(id,account_id,source_id,peer_key,msg_id,kind,root_id,relative_path,final_path,caption,device,inode,size,mtime_ns,sha256,file_version,state,protected,favorite)
 VALUES(NULLIF(:id,0),:account_id,:source_id,:peer_key,:msg_id,:kind,:root_id,:relative_path,:final_path,:caption,:device,:inode,:size,:mtime_ns,:sha256,1,:state,:protected,:favorite)
 ON CONFLICT(account_id,final_path) DO UPDATE SET
    source_id=CASE WHEN excluded.source_id>0 THEN excluded.source_id ELSE assets.source_id END,
    peer_key=CASE WHEN excluded.peer_key!='' THEN excluded.peer_key ELSE assets.peer_key END,
    msg_id=CASE WHEN excluded.msg_id>0 THEN excluded.msg_id ELSE assets.msg_id END,
    caption=CASE WHEN excluded.caption!='' THEN excluded.caption ELSE assets.caption END,
    device=excluded.device,inode=excluded.inode,size=excluded.size,mtime_ns=excluded.mtime_ns,
    sha256=CASE WHEN excluded.sha256!='' THEN excluded.sha256 ELSE assets.sha256 END,
    file_version=CASE WHEN assets.device!=excluded.device OR assets.inode!=excluded.inode OR assets.size!=excluded.size OR assets.mtime_ns!=excluded.mtime_ns THEN assets.file_version+1 ELSE assets.file_version END,
    state=excluded.state,updated_at=unixepoch() RETURNING id`, v)
}

func (s *Store) UpsertAsset(ctx context.Context, v *Asset) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.UpsertAsset(v) })
}

// LinkAssetIndex 关联资产与下载索引，重复关联幂等。
func (tx *Tx) LinkAssetIndex(assetID, indexID int64, role string) error {
	if role == "" {
		role = "primary"
	}
	return tx.exec("INSERT OR IGNORE INTO asset_links(asset_id,index_id,role) VALUES(?,?,?)", assetID, indexID, role)
}

// SetAssetFlags 更新保护与收藏标记。
func (tx *Tx) SetAssetFlags(id int64, protected, favorite *bool) error {
	sets := []string{"updated_at=unixepoch()"}
	var args []any
	if protected != nil {
		sets = append(sets, "protected=?")
		args = append(args, *protected)
	}
	if favorite != nil {
		sets = append(sets, "favorite=?")
		args = append(args, *favorite)
	}
	args = append(args, id)
	return changed(tx.db.Exec("UPDATE assets SET "+strings.Join(sets, ",")+" WHERE id=?", args...))
}

// SetAssetState 更新资产状态（healthy/trashed/missing 等）。
func (tx *Tx) SetAssetState(id int64, state string) error {
	return changed(tx.db.Exec("UPDATE assets SET state=?,updated_at=unixepoch() WHERE id=?", state, id))
}

// RefreshAssetIdentity 在硬链接替换后同步文件身份，不改变内容摘要。
func (tx *Tx) RefreshAssetIdentity(id, device, inode, mtimeNS int64) error {
	return changed(tx.db.Exec("UPDATE assets SET device=?,inode=?,mtime_ns=?,updated_at=unixepoch() WHERE id=?", device, inode, mtimeNS, id))
}

func (r queries) MediaProbeFor(assetID int64) (MediaProbe, error) {
	return get[MediaProbe](r, "SELECT * FROM media_probe WHERE asset_id=?", assetID)
}

func (tx *Tx) SaveMediaProbe(v MediaProbe) error {
	v.AudioCodecsJSON = jsonArray(v.AudioCodecsJSON)
	v.SubtitleStreamsJSON = jsonArray(v.SubtitleStreamsJSON)
	v.StreamsJSON = jsonArray(v.StreamsJSON)
	_, err := tx.db.NamedExec(`INSERT INTO media_probe(asset_id,file_version,probe_version,format,video_codec,audio_codecs_json,subtitle_streams_json,width,height,fps,streams_json,duration_ms,bit_rate,status,checked_at)
 VALUES(:asset_id,:file_version,:probe_version,:format,:video_codec,:audio_codecs_json,:subtitle_streams_json,:width,:height,:fps,:streams_json,:duration_ms,:bit_rate,:status,unixepoch())
 ON CONFLICT(asset_id) DO UPDATE SET
    file_version=excluded.file_version,probe_version=excluded.probe_version,format=excluded.format,
    video_codec=excluded.video_codec,audio_codecs_json=excluded.audio_codecs_json,
    subtitle_streams_json=excluded.subtitle_streams_json,width=excluded.width,height=excluded.height,
    fps=excluded.fps,streams_json=excluded.streams_json,duration_ms=excluded.duration_ms,
    bit_rate=excluded.bit_rate,status=excluded.status,checked_at=unixepoch()`, v)
	return err
}

func jsonArray(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !json.Valid([]byte(s)) || !strings.HasPrefix(s, "[") {
		return "[]"
	}
	return s
}

func (r queries) AssetDerivative(assetID int64, kind string, version int64, preset string) (AssetDerivative, error) {
	return get[AssetDerivative](r, "SELECT * FROM asset_derivatives WHERE asset_id=? AND kind=? AND source_version=? AND preset=?", assetID, kind, version, preset)
}

func (r queries) AssetDerivativeByID(id int64) (AssetDerivative, error) {
	return get[AssetDerivative](r, "SELECT * FROM asset_derivatives WHERE id=?", id)
}

func (r queries) AssetDerivatives(assetID int64) ([]AssetDerivative, error) {
	return list[AssetDerivative](r, "SELECT * FROM asset_derivatives WHERE asset_id=? ORDER BY id", assetID)
}

// IsDerivativeOutput 判断资产是否为转码产物，避免对衍生文件再次转码。
func (r queries) IsDerivativeOutput(assetID int64) (bool, error) {
	n, err := get[int](r, "SELECT count(*) FROM asset_derivatives WHERE output_asset_id=? AND kind='transcode'", assetID)
	return n > 0, err
}

// SaveAssetDerivative 按 (asset_id, kind, source_version, preset) 幂等建立衍生记录。
func (tx *Tx) SaveAssetDerivative(v *AssetDerivative) error {
	if v.Preset == "" {
		v.Preset = "default"
	}
	if v.Status == "" {
		v.Status = "pending"
	}
	if strings.TrimSpace(v.MetadataJSON) == "" || !json.Valid([]byte(v.MetadataJSON)) {
		v.MetadataJSON = "{}"
	}
	return tx.saveID(&v.ID, `INSERT INTO asset_derivatives(id,asset_id,kind,source_version,preset,relative_path,output_asset_id,status,metadata_json)
 VALUES(NULLIF(:id,0),:asset_id,:kind,:source_version,:preset,:relative_path,:output_asset_id,:status,:metadata_json)
 ON CONFLICT(asset_id,kind,source_version,preset) DO UPDATE SET
    relative_path=CASE WHEN excluded.relative_path!='' THEN excluded.relative_path ELSE asset_derivatives.relative_path END,
    output_asset_id=CASE WHEN excluded.output_asset_id>0 THEN excluded.output_asset_id ELSE asset_derivatives.output_asset_id END,
    status=excluded.status,metadata_json=excluded.metadata_json RETURNING id`, v)
}

// SetDerivativeStatus 仅在状态实际变化时更新，供串行队列防重复启动。
func (tx *Tx) SetDerivativeStatus(id int64, from, to string) error {
	return changed(tx.db.Exec("UPDATE asset_derivatives SET status=? WHERE id=? AND status=?", to, id, from))
}

// PendingTranscodes 返回待处理转码衍生记录（自动转码队列）。
func (r queries) PendingTranscodes(accountID int64, limit int) ([]AssetDerivative, error) {
	if limit <= 0 {
		limit = 20
	}
	return list[AssetDerivative](r, `SELECT d.* FROM asset_derivatives d JOIN assets a ON a.id=d.asset_id
 WHERE d.kind='transcode' AND d.status='pending' AND a.account_id=? ORDER BY d.id LIMIT ?`, accountID, limit)
}

// TranscodeView 联表返回转码记录与源资产信息。
type TranscodeView struct {
	AssetDerivative
	AssetPath  string `db:"asset_path" json:"asset_path"`
	AccountID  int64  `db:"account_id" json:"account_id"`
	OutputPath string `db:"output_path" json:"output_path"`
}

func (r queries) Transcodes(accountID int64, limit int) ([]TranscodeView, error) {
	if limit <= 0 {
		limit = 100
	}
	return list[TranscodeView](r, `SELECT d.*, a.final_path AS asset_path, a.account_id AS account_id,
 coalesce((SELECT final_path FROM assets WHERE id=d.output_asset_id),'') AS output_path
 FROM asset_derivatives d JOIN assets a ON a.id=d.asset_id
 WHERE d.kind='transcode' AND a.account_id=? ORDER BY d.id DESC LIMIT ?`, accountID, limit)
}

func (r queries) Fingerprints(assetID, version int64) ([]Fingerprint, error) {
	return list[Fingerprint](r, "SELECT * FROM fingerprints WHERE asset_id=? AND version=? ORDER BY frame_no", assetID, version)
}

func (tx *Tx) SaveFingerprints(assetID, version int64, frames []Fingerprint) error {
	if err := tx.exec("DELETE FROM fingerprints WHERE asset_id=? AND version=?", assetID, version); err != nil {
		return err
	}
	for _, f := range frames {
		f.AssetID, f.Version = assetID, version
		if _, err := tx.db.NamedExec("INSERT OR REPLACE INTO fingerprints(asset_id,version,frame_no,hash,quality) VALUES(:asset_id,:version,:frame_no,:hash,:quality)", f); err != nil {
			return err
		}
	}
	return nil
}

func (r queries) SimilarPair(id int64) (SimilarPair, error) {
	return get[SimilarPair](r, "SELECT * FROM similar_pairs WHERE id=?", id)
}

func (r queries) SimilarPairs(accountID int64) ([]SimilarPair, error) {
	return list[SimilarPair](r, `SELECT p.* FROM similar_pairs p
 JOIN assets l ON l.id=p.left_id JOIN assets rgt ON rgt.id=p.right_id
 WHERE l.account_id=? AND rgt.account_id=? ORDER BY p.id`, accountID, accountID)
}

// SaveSimilarPair 以有序对唯一保存；内容版本变化时重置旧判断。
func (tx *Tx) SaveSimilarPair(v *SimilarPair) error {
	if v.LeftID > v.RightID {
		v.LeftID, v.RightID = v.RightID, v.LeftID
	}
	if v.Decision == "" {
		v.Decision = "pending"
	}
	return tx.saveID(&v.ID, `INSERT INTO similar_pairs(id,left_id,right_id,score,decision,version,preferred_asset_id,policy_rev,explanation)
 VALUES(NULLIF(:id,0),:left_id,:right_id,:score,:decision,:version,:preferred_asset_id,:policy_rev,:explanation)
 ON CONFLICT(left_id,right_id) DO UPDATE SET
    score=excluded.score,version=excluded.version,
    decision=CASE WHEN similar_pairs.version!=excluded.version THEN 'pending' ELSE similar_pairs.decision END,
    preferred_asset_id=CASE WHEN similar_pairs.version!=excluded.version THEN 0 ELSE similar_pairs.preferred_asset_id END,
    explanation=CASE WHEN similar_pairs.version!=excluded.version THEN '' ELSE similar_pairs.explanation END RETURNING id`, v)
}

// SetSimilarPairDecision 记录人工判断或推荐结果。
func (tx *Tx) SetSimilarPairDecision(id int64, decision string, preferredAssetID, policyRev int64, explanation string) error {
	return changed(tx.db.Exec("UPDATE similar_pairs SET decision=?,preferred_asset_id=?,policy_rev=?,explanation=? WHERE id=?",
		decision, preferredAssetID, policyRev, explanation, id))
}

func (r queries) SubtitleCandidate(id int64) (SubtitleCandidate, error) {
	return get[SubtitleCandidate](r, "SELECT * FROM subtitle_candidates WHERE id=?", id)
}

// SubtitleCandidatesFor 返回同账号同对话的未过期候选，供排序推荐。
func (r queries) SubtitleCandidatesFor(accountID int64, peerKey string) ([]SubtitleCandidate, error) {
	return list[SubtitleCandidate](r, `SELECT * FROM subtitle_candidates
 WHERE account_id=? AND peer_key=? AND (expires_at=0 OR expires_at>unixepoch()) ORDER BY msg_id`, accountID, peerKey)
}

func (r queries) PairedSubtitles(assetID int64) ([]SubtitleCandidate, error) {
	return list[SubtitleCandidate](r, "SELECT * FROM subtitle_candidates WHERE paired_asset_id=? ORDER BY id", assetID)
}

func (tx *Tx) SaveSubtitleCandidate(v *SubtitleCandidate) error {
	return tx.saveID(&v.ID, `INSERT INTO subtitle_candidates(id,account_id,source_id,peer_key,msg_id,grouped_id,reply_to,file_name,stem,ext,lang,size,paired_asset_id,match_basis,local_path,expires_at)
 VALUES(NULLIF(:id,0),:account_id,:source_id,:peer_key,:msg_id,:grouped_id,:reply_to,:file_name,:stem,:ext,:lang,:size,:paired_asset_id,:match_basis,:local_path,:expires_at)
 ON CONFLICT(account_id,peer_key,msg_id) DO UPDATE SET
    grouped_id=excluded.grouped_id,reply_to=excluded.reply_to,file_name=excluded.file_name,
    stem=excluded.stem,ext=excluded.ext,lang=excluded.lang,size=excluded.size,
    local_path=CASE WHEN excluded.local_path!='' THEN excluded.local_path ELSE subtitle_candidates.local_path END,
    expires_at=excluded.expires_at RETURNING id`, v)
}

// PairSubtitle 记录字幕与资产的配对结果。
func (tx *Tx) PairSubtitle(id, assetID int64, matchBasis, localPath string) error {
	return changed(tx.db.Exec("UPDATE subtitle_candidates SET paired_asset_id=?,match_basis=?,local_path=? WHERE id=?", assetID, matchBasis, localPath, id))
}

// UnpairSubtitle 解除配对但保留候选记录与已下载文件。
func (tx *Tx) UnpairSubtitle(id, assetID int64) error {
	return changed(tx.db.Exec("UPDATE subtitle_candidates SET paired_asset_id=0,match_basis='' WHERE id=? AND paired_asset_id=?", id, assetID))
}

// TaskByMessage 查找消息对应的最近任务，供资产详情与字幕匹配回查。
func (r queries) TaskByMessage(accountID int64, peerKey string, msgID int64) (Task, error) {
	return get[Task](r, "SELECT * FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=? ORDER BY id DESC LIMIT 1", accountID, peerKey, msgID)
}

// AssetDurationSec 优先取实测时长，缺失时回退任务声明时长。
func (r queries) AssetDurationSec(a Asset) (float64, error) {
	p, err := r.MediaProbeFor(a.ID)
	if err == nil && p.DurationMS > 0 && p.FileVersion == a.FileVersion {
		return float64(p.DurationMS) / 1000, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	t, err := r.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return t.DurationSec, nil
}
