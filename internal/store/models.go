package store

// 时间使用 Unix 秒，可空列用指针保留 NULL 语义。
type Setting struct {
	Key       string `db:"key" json:"key"`
	Value     string `db:"value" json:"value"`
	Encrypted bool   `db:"encrypted" json:"encrypted"`
	UpdatedAt int64  `db:"updated_at" json:"updated_at"`
}

type Dialog struct {
	PeerKey    string `db:"peer_key" json:"peer_key"`
	PeerType   string `db:"peer_type" json:"peer_type"`
	RawPeerID  int64  `db:"raw_peer_id" json:"raw_peer_id"`
	TDLChatArg string `db:"tdl_chat_arg" json:"tdl_chat_arg"`
	Title      string `db:"title" json:"title"`
	Username   string `db:"username" json:"username"`
	UpdatedAt  int64  `db:"updated_at" json:"updated_at"`
}

type Source struct {
	Deleted              bool   `db:"deleted" json:"-"`
	IsSystem             bool   `db:"is_system" json:"is_system"`
	ID                   int64  `db:"id" json:"id"`
	AccountID            int64  `db:"account_id" json:"account_id"`
	PeerKey              string `db:"peer_key" json:"peer_key"`
	PeerType             string `db:"peer_type" json:"peer_type"`
	RawPeerID            int64  `db:"raw_peer_id" json:"raw_peer_id"`
	TDLChatArg           string `db:"tdl_chat_arg" json:"tdl_chat_arg"`
	Title                string `db:"title" json:"title"`
	Username             string `db:"username" json:"username"`
	Enabled              bool   `db:"enabled" json:"enabled"`
	AutoWatch            bool   `db:"auto_watch" json:"auto_watch"`
	PollIntervalSec      int64  `db:"poll_interval_sec" json:"poll_interval_sec"`
	WatermarkInitialized bool   `db:"watermark_initialized" json:"watermark_initialized"`
	LastSeenMsgID        int64  `db:"last_seen_msg_id" json:"last_seen_msg_id"`
	LastPolledAt         *int64 `db:"last_polled_at" json:"last_polled_at"`
	TargetDir            string `db:"target_dir" json:"target_dir"`
	MediaMode            string `db:"media_mode" json:"media_mode"`
	NamingTemplate       string `db:"naming_template" json:"naming_template"`
	FilterRulesJSON      string `db:"filter_rules_json" json:"filter_rules_json"`
	RoutingRulesJSON     string `db:"routing_rules_json" json:"routing_rules_json"`
	ContextTagJSON       string `db:"context_tag_json" json:"-"`
	ScopeJSON            string `db:"scope_json" json:"scope_json"`
	AdPolicyJSON         string `db:"ad_policy_json" json:"ad_policy_json"`
	UpdatedAt            int64  `db:"updated_at" json:"updated_at"`
}

type ContextTagState struct {
	Tags        []string `json:"tags"`
	AnchorMsgID int64    `json:"anchor_msg_id"`
	AnchorDate  int64    `json:"anchor_date"`
	ExpiresAt   int64    `json:"expires_at"`
}

type MediaGroup struct {
	ID           int64  `db:"id" json:"id"`
	SourceID     int64  `db:"source_id" json:"source_id"`
	PeerKey      string `db:"peer_key" json:"peer_key"`
	GroupedID    int64  `db:"grouped_id" json:"grouped_id"`
	Origin       string `db:"origin" json:"origin"`
	MessagesJSON string `db:"messages_json" json:"messages_json"`
	FirstSeenAt  int64  `db:"first_seen_at" json:"first_seen_at"`
	LastSeenAt   int64  `db:"last_seen_at" json:"last_seen_at"`
}

type Counter struct {
	SourceID    int64 `db:"source_id" json:"source_id"`
	SeasonYear  int64 `db:"season_year" json:"season_year"`
	NextEpisode int64 `db:"next_episode" json:"next_episode"`
}

type ScanJob struct {
	ID              int64  `db:"id" json:"id"`
	SourceID        int64  `db:"source_id" json:"source_id"`
	Mode            string `db:"mode" json:"mode"`
	ParamsJSON      string `db:"params_json" json:"params_json"`
	UpperBoundMsgID int64  `db:"upper_bound_msg_id" json:"upper_bound_msg_id"`
	CursorMsgID     int64  `db:"cursor_msg_id" json:"cursor_msg_id"`
	Status          string `db:"status" json:"status"`
	ScannedCount    int64  `db:"scanned_count" json:"scanned_count"`
	MatchedCount    int64  `db:"matched_count" json:"matched_count"`
	SkippedCount    int64  `db:"skipped_count" json:"skipped_count"`
	ErrorMsg        string `db:"error_msg" json:"error_msg"`
	CreatedAt       int64  `db:"created_at" json:"created_at"`
	UpdatedAt       int64  `db:"updated_at" json:"updated_at"`
}

type Batch struct {
	ID                int64  `db:"id" json:"id"`
	Namespace         string `db:"namespace" json:"namespace"`
	BatchDir          string `db:"batch_dir" json:"batch_dir"`
	ManifestFilesJSON string `db:"manifest_files_json" json:"manifest_files_json"`
	TaskIDsJSON       string `db:"task_ids_json" json:"task_ids_json"`
	Status            string `db:"status" json:"status"`
	InterruptedReason string `db:"interrupted_reason" json:"interrupted_reason"`
	CanContinue       bool   `db:"can_continue" json:"can_continue"`
	CreatedAt         int64  `db:"created_at" json:"created_at"`
	UpdatedAt         int64  `db:"updated_at" json:"updated_at"`
}

type Task struct {
	// 列表查询附带的目标信息，不写入任务表，也不直接暴露网盘绑定。
	SourceTargetDir    string  `db:"source_target_dir" json:"-"`
	BoundDriveID       *string `db:"bound_drive_id" json:"-"`
	ID                 int64   `db:"id" json:"id"`
	AccountID          int64   `db:"account_id" json:"account_id"`
	SourceID           int64   `db:"source_id" json:"source_id"`
	ScanJobID          *int64  `db:"scan_job_id" json:"scan_job_id"`
	BatchID            *int64  `db:"batch_id" json:"batch_id"`
	AttemptID          int64   `db:"attempt_id" json:"attempt_id"`
	PeerKey            string  `db:"peer_key" json:"peer_key"`
	MsgID              int64   `db:"msg_id" json:"msg_id"`
	GroupedID          int64   `db:"grouped_id" json:"grouped_id"`
	PartIndex          int64   `db:"part_index" json:"part_index"`
	PartTotal          int64   `db:"part_total" json:"part_total"`
	TGFileUniqueID     string  `db:"tg_file_unique_id" json:"tg_file_unique_id"`
	FileName           string  `db:"file_name" json:"file_name"`
	FileSize           int64   `db:"file_size" json:"file_size"`
	DurationSec        float64 `db:"duration_sec" json:"duration_sec"`
	Width              int64   `db:"width" json:"width"`
	Height             int64   `db:"height" json:"height"`
	MIMEType           string  `db:"mime_type" json:"mime_type"`
	Caption            string  `db:"caption" json:"caption"`
	MsgDate            int64   `db:"msg_date" json:"msg_date"`
	TDLMsgJSON         string  `db:"tdl_msg_json" json:"-"`
	SeasonYear         int64   `db:"season_year" json:"season_year"`
	EpisodeNum         int64   `db:"episode_num" json:"episode_num"`
	DownloadVerifiedAt *int64  `db:"download_verified_at" json:"download_verified_at"`
	VerifiedSize       int64   `db:"verified_size" json:"verified_size"`
	VerifiedSHA256     string  `db:"verified_sha256" json:"verified_sha256"`
	PublishState       string  `db:"publish_state" json:"publish_state"`
	IntendedFinalPath  string  `db:"intended_final_path" json:"intended_final_path"`
	StagingPath        string  `db:"staging_path" json:"staging_path"`
	FinalPath          string  `db:"final_path" json:"final_path"`
	Status             string  `db:"status" json:"status"`
	PauseReason        string  `db:"pause_reason" json:"pause_reason"`
	DownloadedBytes    int64   `db:"downloaded_bytes" json:"downloaded_bytes"`
	RetryCount         int64   `db:"retry_count" json:"retry_count"`
	ErrorCode          string  `db:"error_code" json:"error_code"`
	ErrorMsg           string  `db:"error_msg" json:"error_msg"`
	NFOGenerated       bool    `db:"nfo_generated" json:"nfo_generated"`
	PosterGenerated    bool    `db:"poster_generated" json:"poster_generated"`
	AssetWarning       string  `db:"asset_warning" json:"asset_warning"`
	MediaRefreshState  string  `db:"media_refresh_state" json:"media_refresh_state"`
	MediaRefreshError  string  `db:"media_refresh_error" json:"media_refresh_error"`
	MediaRefreshedAt   *int64  `db:"media_refreshed_at" json:"media_refreshed_at"`
	Priority           int64   `db:"priority" json:"priority"`
	RedownloadStrategy string  `db:"redownload_strategy" json:"redownload_strategy"`
	ReplacesTaskID     *int64  `db:"replaces_task_id" json:"replaces_task_id"`
	SupersededByTaskID *int64  `db:"superseded_by_task_id" json:"superseded_by_task_id"`
	MatchedRuleName    string  `db:"matched_rule_name" json:"matched_rule_name"`
	MatchedTagsJSON    string  `db:"matched_tags_json" json:"matched_tags_json"`
	ResolvedTargetDir  string  `db:"resolved_target_dir" json:"resolved_target_dir"`
	ResolvedMediaMode  string  `db:"resolved_media_mode" json:"resolved_media_mode"`
	ResolvedCategory   string  `db:"resolved_category" json:"resolved_category"`
	ResolvedTemplate   string  `db:"resolved_template" json:"resolved_template"`
	NFOGenresJSON      string  `db:"nfo_genres_json" json:"nfo_genres_json"`
	ExtraTagsJSON      string  `db:"extra_tags_json" json:"extra_tags_json"`
	StallRetryCount    int64   `db:"stall_retry_count" json:"stall_retry_count"`
	ManualRank         int64   `db:"manual_rank" json:"manual_rank"`
	IntakeID           string  `db:"intake_id" json:"intake_id"`
	CodecHint          string  `db:"codec_hint" json:"codec_hint"`
	PoolID             int64   `db:"pool_id" json:"pool_id"`
	CreatedAt          int64   `db:"created_at" json:"created_at"`
	CompletedAt        *int64  `db:"completed_at" json:"completed_at"`
}

func (a Task) EffectiveTargetDir(s Source) string {
	if a.ResolvedTargetDir != "" {
		return a.ResolvedTargetDir
	}
	return s.TargetDir
}

func (a Task) EffectiveMediaMode(s Source) string {
	if a.ResolvedMediaMode != "" {
		return a.ResolvedMediaMode
	}
	return s.MediaMode
}

func (a Task) EffectiveTemplate(s Source) string {
	if a.ResolvedTemplate != "" {
		return a.ResolvedTemplate
	}
	return s.NamingTemplate
}

type Downloaded struct {
	ID             int64  `db:"id" json:"id"`
	AccountID      int64  `db:"account_id" json:"account_id"`
	PeerKey        string `db:"peer_key" json:"peer_key"`
	MsgID          int64  `db:"msg_id" json:"msg_id"`
	TGFileUniqueID string `db:"tg_file_unique_id" json:"tg_file_unique_id"`
	FileSize       int64  `db:"file_size" json:"file_size"`
	FileSHA256     string `db:"file_sha256" json:"file_sha256"`
	FinalPath      string `db:"final_path" json:"final_path"`
	CreatedAt      int64  `db:"created_at" json:"created_at"`
}

type AuditLog struct {
	ID         int64  `db:"id" json:"id"`
	Level      string `db:"level" json:"level"`
	Category   string `db:"category" json:"category"`
	SourceID   *int64 `db:"source_id" json:"source_id"`
	TaskID     *int64 `db:"task_id" json:"task_id"`
	Message    string `db:"message" json:"message"`
	DetailJSON string `db:"detail_json" json:"detail_json"`
	CreatedAt  int64  `db:"created_at" json:"created_at"`
}

type MediaRefreshJob struct {
	ID          int64  `db:"id" json:"id"`
	TaskIDsJSON string `db:"task_ids_json" json:"task_ids_json"`
	ItemsJSON   string `db:"items_json" json:"items_json"`
	TargetURL   string `db:"target_url" json:"target_url"`
	Status      string `db:"status" json:"status"`
	Attempts    int    `db:"attempts" json:"attempts"`
	NextRetryAt int64  `db:"next_retry_at" json:"next_retry_at"`
	LastError   string `db:"last_error" json:"last_error"`
	CreatedAt   int64  `db:"created_at" json:"created_at"`
	UpdatedAt   int64  `db:"updated_at" json:"updated_at"`
}
