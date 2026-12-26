package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

// 50 项功能升级共用的新表模型与 Plans/Jobs 基础设施。

var (
	ErrPlanExpired  = errors.New("计划已过期，请重新生成预览")
	ErrPlanConflict = errors.New("同一请求号提交了不同参数")
	ErrPlanRevision = errors.New("计划版本已变化，请刷新后重试")
	ErrJobConflict  = errors.New("同类作业已在进行中")
	ErrJobTerminal  = errors.New("作业已结束")
)

// PlanTTL 是预览计划默认有效期。
const PlanTTL = 30 * time.Minute

type Plan struct {
	ID          string `db:"id" json:"plan_id"`
	AccountID   int64  `db:"account_id" json:"account_id"`
	Kind        string `db:"kind" json:"kind"`
	Revision    int64  `db:"revision" json:"revision"`
	ExpiresAt   int64  `db:"expires_at" json:"expires_at"`
	RequestHash string `db:"request_hash" json:"-"`
	PayloadJSON string `db:"payload_json" json:"-"`
	CreatedAt   int64  `db:"created_at" json:"created_at"`
}

type PlanItem struct {
	PlanID      string `db:"plan_id" json:"plan_id"`
	ItemKey     string `db:"item_key" json:"id"`
	Version     string `db:"version" json:"version"`
	Decision    string `db:"decision" json:"decision"`
	Selected    bool   `db:"selected" json:"selected"`
	PayloadJSON string `db:"payload_json" json:"-"`
	Result      string `db:"result" json:"result"`
	TaskID      int64  `db:"task_id" json:"task_id,omitempty"`
	Reason      string `db:"reason" json:"reason,omitempty"`
}

type PlanCommit struct {
	AccountID    int64  `db:"account_id" json:"account_id"`
	Kind         string `db:"kind" json:"kind"`
	RequestID    string `db:"request_id" json:"request_id"`
	RequestHash  string `db:"request_hash" json:"-"`
	ResponseJSON string `db:"response_json" json:"-"`
	CreatedAt    int64  `db:"created_at" json:"created_at"`
}

type Job struct {
	ID          string `db:"id" json:"id"`
	AccountID   int64  `db:"account_id" json:"account_id"`
	Kind        string `db:"kind" json:"kind"`
	DedupeKey   string `db:"dedupe_key" json:"dedupe_key,omitempty"`
	State       string `db:"state" json:"state"`
	Progress    int64  `db:"progress" json:"progress"`
	Cursor      string `db:"cursor" json:"cursor"`
	PayloadJSON string `db:"payload_json" json:"-"`
	ResultJSON  string `db:"result_json" json:"result"`
	LeaseUntil  int64  `db:"lease_until" json:"lease_until,omitempty"`
	Attempt     int64  `db:"attempt" json:"attempt"`
	NextAt      int64  `db:"next_at" json:"next_at"`
	ErrorCode   string `db:"error_code" json:"error_code"`
	ErrorMsg    string `db:"error_msg" json:"error_msg"`
	CreatedAt   int64  `db:"created_at" json:"created_at"`
	UpdatedAt   int64  `db:"updated_at" json:"updated_at"`
}

func (j Job) Terminal() bool {
	switch j.State {
	case "completed", "failed", "cancelled":
		return true
	}
	return false
}

type QuotaReservation struct {
	ID         int64  `db:"id" json:"id"`
	AccountID  int64  `db:"account_id" json:"account_id"`
	Day        string `db:"day" json:"day"`
	TaskID     int64  `db:"task_id" json:"task_id"`
	Generation int64  `db:"generation" json:"generation"`
	Bytes      int64  `db:"bytes" json:"bytes"`
	State      string `db:"state" json:"state"`
	CreatedAt  int64  `db:"created_at" json:"created_at"`
	UpdatedAt  int64  `db:"updated_at" json:"updated_at"`
}

type CompletionAction struct {
	ID           int64  `db:"id" json:"id"`
	AccountID    int64  `db:"account_id" json:"account_id"`
	Scope        string `db:"scope" json:"scope"`
	TaskIDsJSON  string `db:"task_ids_json" json:"task_ids"`
	TriggerMode  string `db:"trigger_mode" json:"trigger_mode"`
	ActionsJSON  string `db:"actions_json" json:"actions"`
	State        string `db:"state" json:"state"`
	ReceiptsJSON string `db:"receipts_json" json:"receipts"`
	Revision     int64  `db:"revision" json:"revision"`
	CreatedAt    int64  `db:"created_at" json:"created_at"`
	UpdatedAt    int64  `db:"updated_at" json:"updated_at"`
}

type ReplyWatch struct {
	ID             int64  `db:"id" json:"id"`
	SourceID       int64  `db:"source_id" json:"source_id"`
	PostID         int64  `db:"post_id" json:"post_id"`
	DiscussionPeer string `db:"discussion_peer" json:"discussion_peer"`
	RootID         int64  `db:"root_id" json:"root_id"`
	Cursor         int64  `db:"cursor" json:"cursor"`
	NextAt         int64  `db:"next_at" json:"next_at"`
	State          string `db:"state" json:"state"`
	UpdatedAt      int64  `db:"updated_at" json:"updated_at"`
}

type TaskOrigin struct {
	TaskID         int64  `db:"task_id" json:"task_id"`
	ParentSourceID int64  `db:"parent_source_id" json:"parent_source_id"`
	PostID         int64  `db:"post_id" json:"post_id"`
	DiscussionPeer string `db:"discussion_peer" json:"discussion_peer"`
	CommentMsgID   int64  `db:"comment_msg_id" json:"comment_msg_id"`
}

type CatalogItem struct {
	ID             int64   `db:"id" json:"id"`
	AccountID      int64   `db:"account_id" json:"account_id"`
	SourceID       int64   `db:"source_id" json:"source_id"`
	PeerKey        string  `db:"peer_key" json:"peer_key"`
	MsgID          int64   `db:"msg_id" json:"msg_id"`
	GroupedID      int64   `db:"grouped_id" json:"grouped_id"`
	MsgDate        int64   `db:"msg_date" json:"msg_date"`
	SenderKind     string  `db:"sender_kind" json:"sender_kind"`
	SenderID       int64   `db:"sender_id" json:"sender_id"`
	TopicID        int64   `db:"topic_id" json:"topic_id"`
	CaptionExcerpt string  `db:"caption_excerpt" json:"caption_excerpt"`
	TagsText       string  `db:"tags_text" json:"tags_text"`
	FileName       string  `db:"file_name" json:"file_name"`
	Size           int64   `db:"size" json:"size"`
	Duration       float64 `db:"duration" json:"duration"`
	Width          int64   `db:"width" json:"width"`
	Height         int64   `db:"height" json:"height"`
	Rotation       int64   `db:"rotation" json:"rotation"`
	CodecHint      string  `db:"codec_hint" json:"codec_hint"`
	RawJSON        string  `db:"raw_json" json:"-"`
	Revision       string  `db:"revision" json:"revision"`
	ExpiresAt      int64   `db:"expires_at" json:"expires_at"`
}

type CatalogDecision struct {
	ItemID           int64  `db:"item_id" json:"item_id"`
	DecisionSourceID int64  `db:"decision_source_id" json:"decision_source_id"`
	RuleRev          string `db:"rule_rev" json:"rule_rev"`
	DecisionJSON     string `db:"decision_json" json:"decision"`
}

type MessageRevision struct {
	ID           int64  `db:"id" json:"id"`
	AccountID    int64  `db:"account_id" json:"account_id"`
	SourceID     int64  `db:"source_id" json:"source_id"`
	PeerKey      string `db:"peer_key" json:"peer_key"`
	MsgID        int64  `db:"msg_id" json:"msg_id"`
	Revision     string `db:"revision" json:"revision"`
	EditDate     int64  `db:"edit_date" json:"edit_date"`
	DocumentID   int64  `db:"document_id" json:"document_id"`
	FileSize     int64  `db:"file_size" json:"file_size"`
	CaptionNorm  string `db:"caption_norm" json:"caption_norm"`
	DecisionJSON string `db:"decision_json" json:"decision"`
	Status       string `db:"status" json:"status"`
	CreatedAt    int64  `db:"created_at" json:"created_at"`
}

type CommandReceipt struct {
	ID         int64  `db:"id" json:"id"`
	Channel    string `db:"channel" json:"channel"`
	ExternalID string `db:"external_id" json:"external_id"`
	AccountID  int64  `db:"account_id" json:"account_id"`
	Action     string `db:"action" json:"action"`
	ResultJSON string `db:"result_json" json:"result"`
	CreatedAt  int64  `db:"created_at" json:"created_at"`
}

type SourceHealth struct {
	SourceID    int64  `db:"source_id" json:"source_id"`
	State       string `db:"state" json:"state"`
	LastOK      *int64 `db:"last_ok" json:"last_ok"`
	Reason      string `db:"reason" json:"reason"`
	Consecutive int64  `db:"consecutive" json:"consecutive"`
	NextCheck   int64  `db:"next_check" json:"next_check"`
	UpdatedAt   int64  `db:"updated_at" json:"updated_at"`
}

type Asset struct {
	ID           int64  `db:"id" json:"id"`
	AccountID    int64  `db:"account_id" json:"account_id"`
	SourceID     int64  `db:"source_id" json:"source_id"`
	PeerKey      string `db:"peer_key" json:"peer_key"`
	MsgID        int64  `db:"msg_id" json:"msg_id"`
	Kind         string `db:"kind" json:"kind"`
	RootID       string `db:"root_id" json:"root_id"`
	RelativePath string `db:"relative_path" json:"relative_path"`
	FinalPath    string `db:"final_path" json:"final_path"`
	Caption      string `db:"caption" json:"caption"`
	Device       int64  `db:"device" json:"device"`
	Inode        int64  `db:"inode" json:"inode"`
	Size         int64  `db:"size" json:"size"`
	MtimeNS      int64  `db:"mtime_ns" json:"mtime_ns"`
	SHA256       string `db:"sha256" json:"sha256"`
	FileVersion  int64  `db:"file_version" json:"file_version"`
	State        string `db:"state" json:"state"`
	Protected    bool   `db:"protected" json:"protected"`
	Favorite     bool   `db:"favorite" json:"favorite"`
	CreatedAt    int64  `db:"created_at" json:"created_at"`
	UpdatedAt    int64  `db:"updated_at" json:"updated_at"`
}

type AssetLink struct {
	AssetID int64  `db:"asset_id" json:"asset_id"`
	IndexID int64  `db:"index_id" json:"index_id"`
	Role    string `db:"role" json:"role"`
}

type Fingerprint struct {
	AssetID int64 `db:"asset_id" json:"asset_id"`
	Version int64 `db:"version" json:"version"`
	FrameNo int64 `db:"frame_no" json:"frame_no"`
	Hash    int64 `db:"hash" json:"hash"`
	Quality int64 `db:"quality" json:"quality"`
}

type SimilarPair struct {
	ID               int64   `db:"id" json:"id"`
	LeftID           int64   `db:"left_id" json:"left_id"`
	RightID          int64   `db:"right_id" json:"right_id"`
	Score            float64 `db:"score" json:"score"`
	Decision         string  `db:"decision" json:"decision"`
	Version          int64   `db:"version" json:"version"`
	PreferredAssetID int64   `db:"preferred_asset_id" json:"preferred_asset_id"`
	PolicyRev        int64   `db:"policy_rev" json:"policy_rev"`
	Explanation      string  `db:"explanation" json:"explanation"`
}

type SkipEvent struct {
	ID             int64   `db:"id" json:"id"`
	AccountID      int64   `db:"account_id" json:"account_id"`
	SourceID       int64   `db:"source_id" json:"source_id"`
	PeerKey        string  `db:"peer_key" json:"peer_key"`
	MsgID          int64   `db:"msg_id" json:"msg_id"`
	FileName       string  `db:"file_name" json:"file_name"`
	CaptionExcerpt string  `db:"caption_excerpt" json:"caption_excerpt"`
	Size           int64   `db:"size" json:"size"`
	DurationSec    float64 `db:"duration_sec" json:"duration_sec"`
	Width          int64   `db:"width" json:"width"`
	Height         int64   `db:"height" json:"height"`
	Reason         string  `db:"reason" json:"reason"`
	RuleRev        string  `db:"rule_rev" json:"rule_rev"`
	FirstAt        int64   `db:"first_at" json:"first_at"`
	LastAt         int64   `db:"last_at" json:"last_at"`
	Count          int64   `db:"count" json:"count"`
	DetailsJSON    string  `db:"details_json" json:"details"`
}

type RuleTemplate struct {
	ID        int64  `db:"id" json:"id"`
	Name      string `db:"name" json:"name"`
	Version   int64  `db:"version" json:"version"`
	BodyJSON  string `db:"body_json" json:"body"`
	UpdatedAt int64  `db:"updated_at" json:"updated_at"`
}

type SourceRuleHistory struct {
	ID              int64  `db:"id" json:"id"`
	SourceID        int64  `db:"source_id" json:"source_id"`
	TemplateID      int64  `db:"template_id" json:"template_id"`
	PrevFilterJSON  string `db:"prev_filter_json" json:"-"`
	PrevRoutingJSON string `db:"prev_routing_json" json:"-"`
	Revision        int64  `db:"revision" json:"revision"`
	CreatedAt       int64  `db:"created_at" json:"created_at"`
}

type AdTemplate struct {
	AccountID     int64  `db:"account_id" json:"account_id"`
	SourceID      int64  `db:"source_id" json:"source_id"`
	Day           string `db:"day" json:"day"`
	NormHash      string `db:"norm_hash" json:"norm_hash"`
	SampleExcerpt string `db:"sample_excerpt" json:"sample_excerpt"`
	Hits          int64  `db:"hits" json:"hits"`
}

type MediaProbe struct {
	AssetID             int64  `db:"asset_id" json:"asset_id"`
	FileVersion         int64  `db:"file_version" json:"file_version"`
	ProbeVersion        int64  `db:"probe_version" json:"probe_version"`
	Format              string `db:"format" json:"format"`
	VideoCodec          string `db:"video_codec" json:"video_codec"`
	AudioCodecsJSON     string `db:"audio_codecs_json" json:"audio_codecs"`
	SubtitleStreamsJSON string `db:"subtitle_streams_json" json:"subtitle_streams"`
	Width               int64  `db:"width" json:"width"`
	Height              int64  `db:"height" json:"height"`
	FPS                 string `db:"fps" json:"fps"`
	StreamsJSON         string `db:"streams_json" json:"streams"`
	DurationMS          int64  `db:"duration_ms" json:"duration_ms"`
	BitRate             int64  `db:"bit_rate" json:"bit_rate"`
	Status              string `db:"status" json:"status"`
	CheckedAt           int64  `db:"checked_at" json:"checked_at"`
}

type AssetDerivative struct {
	ID            int64  `db:"id" json:"id"`
	AssetID       int64  `db:"asset_id" json:"asset_id"`
	Kind          string `db:"kind" json:"kind"`
	SourceVersion int64  `db:"source_version" json:"source_version"`
	Preset        string `db:"preset" json:"preset"`
	RelativePath  string `db:"relative_path" json:"relative_path"`
	OutputAssetID int64  `db:"output_asset_id" json:"output_asset_id"`
	Status        string `db:"status" json:"status"`
	MetadataJSON  string `db:"metadata_json" json:"metadata"`
	CreatedAt     int64  `db:"created_at" json:"created_at"`
}

type SubtitleCandidate struct {
	ID            int64  `db:"id" json:"id"`
	AccountID     int64  `db:"account_id" json:"account_id"`
	SourceID      int64  `db:"source_id" json:"source_id"`
	PeerKey       string `db:"peer_key" json:"peer_key"`
	MsgID         int64  `db:"msg_id" json:"msg_id"`
	GroupedID     int64  `db:"grouped_id" json:"grouped_id"`
	ReplyTo       int64  `db:"reply_to" json:"reply_to"`
	FileName      string `db:"file_name" json:"file_name"`
	Stem          string `db:"stem" json:"stem"`
	Ext           string `db:"ext" json:"ext"`
	Lang          string `db:"lang" json:"lang"`
	Size          int64  `db:"size" json:"size"`
	PairedAssetID int64  `db:"paired_asset_id" json:"paired_asset_id"`
	MatchBasis    string `db:"match_basis" json:"match_basis"`
	LocalPath     string `db:"local_path" json:"local_path"`
	ExpiresAt     int64  `db:"expires_at" json:"expires_at"`
}

type StoragePool struct {
	ID        int64  `db:"id" json:"id"`
	Name      string `db:"name" json:"name"`
	Strategy  string `db:"strategy" json:"strategy"`
	Enabled   bool   `db:"enabled" json:"enabled"`
	UpdatedAt int64  `db:"updated_at" json:"updated_at"`
}

type PoolMember struct {
	ID               int64  `db:"id" json:"id"`
	PoolID           int64  `db:"pool_id" json:"pool_id"`
	RootPath         string `db:"root_path" json:"root_path"`
	Subdir           string `db:"subdir" json:"subdir"`
	PriorityOrder    int64  `db:"priority_order" json:"priority_order"`
	Weight           int64  `db:"weight" json:"weight"`
	ReserveBytes     int64  `db:"reserve_bytes" json:"reserve_bytes"`
	MountFingerprint string `db:"mount_fingerprint" json:"mount_fingerprint"`
}

type TrashEntry struct {
	ID            int64  `db:"id" json:"id"`
	AccountID     int64  `db:"account_id" json:"account_id"`
	AssetID       int64  `db:"asset_id" json:"asset_id"`
	PeerKey       string `db:"peer_key" json:"peer_key"`
	MsgID         int64  `db:"msg_id" json:"msg_id"`
	OriginalPath  string `db:"original_path" json:"original_path"`
	TrashPath     string `db:"trash_path" json:"trash_path"`
	CompanionJSON string `db:"companion_json" json:"companions"`
	Size          int64  `db:"size" json:"size"`
	Reason        string `db:"reason" json:"reason"`
	PurgeAfter    int64  `db:"purge_after" json:"purge_after"`
	State         string `db:"state" json:"state"`
	CreatedAt     int64  `db:"created_at" json:"created_at"`
}

type RetentionExclusion struct {
	AccountID int64  `db:"account_id" json:"account_id"`
	PeerKey   string `db:"peer_key" json:"peer_key"`
	MsgID     int64  `db:"msg_id" json:"msg_id"`
	Reason    string `db:"reason" json:"reason"`
	CreatedAt int64  `db:"created_at" json:"created_at"`
}

type RemoteObject struct {
	ID              int64  `db:"id" json:"id"`
	TaskID          int64  `db:"task_id" json:"task_id"`
	Provider        string `db:"provider" json:"provider"`
	AccountRef      string `db:"account_ref" json:"account_ref"`
	ObjectKey       string `db:"object_key" json:"object_key"`
	UploadID        string `db:"upload_id" json:"upload_id"`
	ConfirmedOffset int64  `db:"confirmed_offset" json:"confirmed_offset"`
	PartsJSON       string `db:"parts_json" json:"parts"`
	ChecksumKind    string `db:"checksum_kind" json:"checksum_kind"`
	ChecksumValue   string `db:"checksum_value" json:"checksum_value"`
	State           string `db:"state" json:"state"`
	UpdatedAt       int64  `db:"updated_at" json:"updated_at"`
}

type ProxyFailoverEvent struct {
	ID         int64  `db:"id" json:"id"`
	FromNodeID string `db:"from_node_id" json:"from_node_id"`
	ToNodeID   string `db:"to_node_id" json:"to_node_id"`
	Reason     string `db:"reason" json:"reason"`
	CreatedAt  int64  `db:"created_at" json:"created_at"`
}

type NodeSample struct {
	ID          int64  `db:"id" json:"id"`
	NodeID      string `db:"node_id" json:"node_id"`
	ConfigRev   int64  `db:"config_rev" json:"config_rev"`
	At          int64  `db:"at" json:"at"`
	OK          bool   `db:"ok" json:"ok"`
	RTTMS       int64  `db:"rtt_ms" json:"rtt_ms"`
	ProbeBPS    int64  `db:"probe_bps" json:"probe_bps"`
	ObservedBPS int64  `db:"observed_bps" json:"observed_bps"`
	Bytes       int64  `db:"bytes" json:"bytes"`
}

type AssetCheck struct {
	ID             int64  `db:"id" json:"id"`
	AssetID        int64  `db:"asset_id" json:"asset_id"`
	Version        int64  `db:"version" json:"version"`
	RunID          string `db:"run_id" json:"run_id"`
	Mode           string `db:"mode" json:"mode"`
	State          string `db:"state" json:"state"`
	CheckedAt      int64  `db:"checked_at" json:"checked_at"`
	ObservedSize   int64  `db:"observed_size" json:"observed_size"`
	ObservedSHA256 string `db:"observed_sha256" json:"observed_sha256"`
	Reason         string `db:"reason" json:"reason"`
}

type Repair struct {
	ID             int64  `db:"id" json:"id"`
	AssetID        int64  `db:"asset_id" json:"asset_id"`
	ExpectedSHA256 string `db:"expected_sha256" json:"expected_sha256"`
	Generation     int64  `db:"generation" json:"generation"`
	TaskID         int64  `db:"task_id" json:"task_id"`
	State          string `db:"state" json:"state"`
	Attempt        int64  `db:"attempt" json:"attempt"`
	NextAt         int64  `db:"next_at" json:"next_at"`
	Reason         string `db:"reason" json:"reason"`
	CreatedAt      int64  `db:"created_at" json:"created_at"`
	UpdatedAt      int64  `db:"updated_at" json:"updated_at"`
}

type TransferEvent struct {
	ID         int64  `db:"id" json:"id"`
	AccountID  int64  `db:"account_id" json:"account_id"`
	TaskID     int64  `db:"task_id" json:"task_id"`
	Generation int64  `db:"generation" json:"generation"`
	AttemptID  int64  `db:"attempt_id" json:"attempt_id"`
	Kind       string `db:"kind" json:"kind"`
	Event      string `db:"event" json:"event"`
	Seq        int64  `db:"seq" json:"seq"`
	Bytes      int64  `db:"bytes" json:"bytes"`
	At         int64  `db:"at" json:"at"`
	SourceID   int64  `db:"source_id" json:"source_id"`
}

type StatsHourly struct {
	AccountID       int64  `db:"account_id" json:"account_id"`
	HourTS          int64  `db:"hour_ts" json:"hour_ts"`
	SourceID        int64  `db:"source_id" json:"source_id"`
	Kind            string `db:"kind" json:"kind"`
	DownloadedBytes int64  `db:"downloaded_bytes" json:"downloaded_bytes"`
	UploadedBytes   int64  `db:"uploaded_bytes" json:"uploaded_bytes"`
	IngestedFiles   int64  `db:"ingested_files" json:"ingested_files"`
	IngestedBytes   int64  `db:"ingested_bytes" json:"ingested_bytes"`
	SuccessCount    int64  `db:"success_count" json:"success_count"`
	FailCount       int64  `db:"fail_count" json:"fail_count"`
}

type ReportDelivery struct {
	ID          int64  `db:"id" json:"id"`
	ProfileID   string `db:"profile_id" json:"profile_id"`
	PeriodKind  string `db:"period_kind" json:"period_kind"`
	PeriodStart int64  `db:"period_start" json:"period_start"`
	Channel     string `db:"channel" json:"channel"`
	State       string `db:"state" json:"state"`
	Attempt     int64  `db:"attempt" json:"attempt"`
	NextAt      int64  `db:"next_at" json:"next_at"`
	LastError   string `db:"last_error" json:"last_error"`
	CreatedAt   int64  `db:"created_at" json:"created_at"`
}

type RecoveryState struct {
	Scope         string `db:"scope" json:"scope"`
	ResourceID    string `db:"resource_id" json:"resource_id"`
	Reason        string `db:"reason" json:"reason"`
	Attempt       int64  `db:"attempt" json:"attempt"`
	NextAt        int64  `db:"next_at" json:"next_at"`
	LastOK        int64  `db:"last_ok" json:"last_ok"`
	ConsecutiveOK int64  `db:"consecutive_ok" json:"consecutive_ok"`
	Revision      int64  `db:"revision" json:"revision"`
	Detail        string `db:"detail" json:"detail"`
}

// HashRequest 为幂等提交计算规范化请求摘要。
func HashRequest(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func jsonObject(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !json.Valid([]byte(s)) {
		return "{}"
	}
	return s
}

func (r queries) GetPlan(id string) (Plan, error) {
	return get[Plan](r, "SELECT * FROM plans WHERE id=?", id)
}

func (r queries) ListPlanItems(planID string) ([]PlanItem, error) {
	return list[PlanItem](r, "SELECT * FROM plan_items WHERE plan_id=? ORDER BY item_key", planID)
}

func (r queries) PlanCommitReceipt(accountID int64, kind, requestID string) (PlanCommit, error) {
	return get[PlanCommit](r, "SELECT * FROM plan_commits WHERE account_id=? AND kind=? AND request_id=?", accountID, kind, requestID)
}

// CreatePlan 建立带条目的预览计划，TTL 为零时取默认 30 分钟。
func (tx *Tx) CreatePlan(v *Plan, items []PlanItem) error {
	if v.Kind == "" {
		return errors.New("计划类型不能为空")
	}
	if v.ID == "" {
		v.ID = uuid.NewString()
	}
	if v.Revision <= 0 {
		v.Revision = 1
	}
	if v.ExpiresAt == 0 {
		v.ExpiresAt = time.Now().Add(PlanTTL).Unix()
	}
	v.PayloadJSON = jsonObject(v.PayloadJSON)
	if _, err := tx.db.NamedExec(`INSERT INTO plans(id,account_id,kind,revision,expires_at,request_hash,payload_json)
 VALUES(:id,:account_id,:kind,:revision,:expires_at,:request_hash,:payload_json)`, *v); err != nil {
		return err
	}
	return tx.SavePlanItems(v.ID, items)
}

func (tx *Tx) SavePlanItems(planID string, items []PlanItem) error {
	for _, item := range items {
		item.PlanID = planID
		item.PayloadJSON = jsonObject(item.PayloadJSON)
		item.Reason = redact.RedactString(item.Reason)
		if _, err := tx.db.NamedExec(`INSERT INTO plan_items(plan_id,item_key,version,decision,selected,payload_json,result,task_id,reason)
 VALUES(:plan_id,:item_key,:version,:decision,:selected,:payload_json,:result,:task_id,:reason)
 ON CONFLICT(plan_id,item_key) DO UPDATE SET
    version=excluded.version,decision=excluded.decision,selected=excluded.selected,
    payload_json=excluded.payload_json,result=excluded.result,task_id=excluded.task_id,reason=excluded.reason`, item); err != nil {
			return err
		}
	}
	return nil
}

// UpdatePlanItemResult 写回逐项执行回执并推进计划版本。
func (tx *Tx) UpdatePlanItemResult(planID, itemKey, result string, taskID int64, reason string) error {
	if err := changed(tx.db.Exec("UPDATE plan_items SET result=?,task_id=?,reason=? WHERE plan_id=? AND item_key=?",
		result, taskID, redact.RedactString(reason), planID, itemKey)); err != nil {
		return err
	}
	return tx.exec("UPDATE plans SET revision=revision+1 WHERE id=?", planID)
}

// PlanCommitRequest 描述一次幂等提交。
type PlanCommitRequest struct {
	AccountID   int64
	Kind        string
	RequestID   string
	RequestHash string
	PlanID      string
	Revision    int64
}

// CommitPlanIdempotent 校验计划有效性后执行 apply，一次事务内保存回执。
// 同请求号同参数重放缓存回执；同请求号异参数返回 ErrPlanConflict（HTTP 409）；
// 计划过期返回 ErrPlanExpired（HTTP 410）；版本不符返回 ErrPlanRevision。
func (tx *Tx) CommitPlanIdempotent(req PlanCommitRequest, apply func(*Tx) (any, error)) (json.RawMessage, error) {
	if req.Kind == "" || strings.TrimSpace(req.RequestID) == "" {
		return nil, errors.New("请求号与动作类型不能为空")
	}
	if req.RequestHash == "" {
		return nil, errors.New("缺少请求摘要")
	}
	prev, err := tx.PlanCommitReceipt(req.AccountID, req.Kind, req.RequestID)
	if err == nil {
		if prev.RequestHash != req.RequestHash {
			return nil, ErrPlanConflict
		}
		return json.RawMessage(prev.ResponseJSON), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if req.PlanID != "" {
		plan, err := tx.GetPlan(req.PlanID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrPlanExpired
		}
		if err != nil {
			return nil, err
		}
		if plan.AccountID != req.AccountID {
			return nil, sql.ErrNoRows
		}
		if plan.ExpiresAt <= time.Now().Unix() {
			return nil, ErrPlanExpired
		}
		if req.Revision != 0 && plan.Revision != req.Revision {
			return nil, ErrPlanRevision
		}
	}
	receipt, err := apply(tx)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	if err := tx.exec(`INSERT INTO plan_commits(account_id,kind,request_id,request_hash,response_json)
 VALUES(?,?,?,?,?)`, req.AccountID, req.Kind, req.RequestID, req.RequestHash, string(body)); err != nil {
		return nil, err
	}
	return body, nil
}

// CommitPlanIdempotent 是 Store 级短事务包装。
func (s *Store) CommitPlanIdempotent(ctx context.Context, req PlanCommitRequest, apply func(*Tx) (any, error)) (json.RawMessage, error) {
	var body json.RawMessage
	err := s.Write(ctx, func(tx *Tx) error {
		var err error
		body, err = tx.CommitPlanIdempotent(req, apply)
		return err
	})
	return body, err
}

func (s *Store) CreatePlan(ctx context.Context, v *Plan, items []PlanItem) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.CreatePlan(v, items) })
}

func (r queries) GetJob(id string) (Job, error) {
	return get[Job](r, "SELECT * FROM jobs WHERE id=?", id)
}

func (r queries) ListJobs(accountID int64, state, kind string, limit, offset int) ([]Job, int, error) {
	where := " WHERE account_id=?"
	args := []any{accountID}
	if state != "" {
		where += " AND state=?"
		args = append(args, state)
	}
	if kind != "" {
		where += " AND kind=?"
		args = append(args, kind)
	}
	total, err := get[int](r, "SELECT count(*) FROM jobs"+where, args...)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 50
	}
	items, err := list[Job](r, "SELECT * FROM jobs"+where+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", append(args, limit, offset)...)
	return items, total, err
}

// CreateJob 建立异步作业；同账号同类型同 dedupe_key 的活跃作业只保留一份。
func (tx *Tx) CreateJob(v *Job) error {
	if v.Kind == "" {
		return errors.New("作业类型不能为空")
	}
	if v.ID == "" {
		v.ID = uuid.NewString()
	}
	if v.State == "" {
		v.State = "pending"
	}
	v.PayloadJSON = jsonObject(v.PayloadJSON)
	v.ResultJSON = jsonObject(v.ResultJSON)
	if v.DedupeKey != "" {
		var existing string
		err := tx.db.Get(&existing, "SELECT id FROM jobs WHERE account_id=? AND kind=? AND dedupe_key=? AND state IN ('pending','running')", v.AccountID, v.Kind, v.DedupeKey)
		if err == nil {
			v.ID = existing
			return ErrJobConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	_, err := tx.db.NamedExec(`INSERT INTO jobs(id,account_id,kind,dedupe_key,state,progress,cursor,payload_json,result_json,next_at)
 VALUES(:id,:account_id,:kind,:dedupe_key,:state,:progress,:cursor,:payload_json,:result_json,:next_at)`, *v)
	return err
}

func (s *Store) CreateJob(ctx context.Context, v *Job) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.CreateJob(v) })
}

// UpdateJobProgress 只更新仍在运行的作业，进度取 0 到 100。
func (tx *Tx) UpdateJobProgress(id string, progress int64, cursor string) error {
	progress = min(max(progress, 0), 100)
	return changed(tx.db.Exec("UPDATE jobs SET progress=?,cursor=?,updated_at=unixepoch() WHERE id=? AND state IN ('pending','running')", progress, cursor, id))
}

func (s *Store) UpdateJobProgress(ctx context.Context, id string, progress int64, cursor string) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.UpdateJobProgress(id, progress, cursor) })
}

func (tx *Tx) CompleteJob(id string, result any) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return changed(tx.db.Exec("UPDATE jobs SET state='completed',progress=100,result_json=?,error_code='',error_msg='',lease_until=0,updated_at=unixepoch() WHERE id=? AND state IN ('pending','running')", string(body), id))
}

func (s *Store) CompleteJob(ctx context.Context, id string, result any) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.CompleteJob(id, result) })
}

func (tx *Tx) FailJob(id, code, msg string) error {
	return changed(tx.db.Exec("UPDATE jobs SET state='failed',error_code=?,error_msg=?,lease_until=0,updated_at=unixepoch() WHERE id=? AND state IN ('pending','running')",
		redact.RedactString(code), redact.RedactString(msg), id))
}

func (s *Store) FailJob(ctx context.Context, id, code, msg string) error {
	return s.Write(ctx, func(tx *Tx) error { return tx.FailJob(id, code, msg) })
}

// CancelJob 请求在安全点取消，已终态的作业返回 ErrJobTerminal。
func (tx *Tx) CancelJob(id string) (Job, error) {
	job, err := tx.GetJob(id)
	if err != nil {
		return Job{}, err
	}
	if job.Terminal() {
		return job, ErrJobTerminal
	}
	if err := tx.exec("UPDATE jobs SET state='cancelled',lease_until=0,updated_at=unixepoch() WHERE id=?", id); err != nil {
		return Job{}, err
	}
	return tx.GetJob(id)
}

func (s *Store) CancelJob(ctx context.Context, id string) (Job, error) {
	var job Job
	err := s.Write(ctx, func(tx *Tx) error {
		var err error
		job, err = tx.CancelJob(id)
		return err
	})
	return job, err
}
