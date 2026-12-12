package store

// 时间使用 Unix 秒，可空列用指针保留 NULL 语义。
type Setting struct {
	Key       string `db:"key"`
	Value     string `db:"value"`
	Encrypted bool   `db:"encrypted"`
	UpdatedAt int64  `db:"updated_at"`
}

type Dialog struct {
	PeerKey    string `db:"peer_key"`
	PeerType   string `db:"peer_type"`
	RawPeerID  int64  `db:"raw_peer_id"`
	TDLChatArg string `db:"tdl_chat_arg"`
	Title      string `db:"title"`
	Username   string `db:"username"`
	UpdatedAt  int64  `db:"updated_at"`
}

type Source struct {
	ID                   int64  `db:"id"`
	AccountID            int64  `db:"account_id"`
	PeerKey              string `db:"peer_key"`
	PeerType             string `db:"peer_type"`
	RawPeerID            int64  `db:"raw_peer_id"`
	TDLChatArg           string `db:"tdl_chat_arg"`
	Title                string `db:"title"`
	Username             string `db:"username"`
	Enabled              bool   `db:"enabled"`
	AutoWatch            bool   `db:"auto_watch"`
	PollIntervalSec      int64  `db:"poll_interval_sec"`
	WatermarkInitialized bool   `db:"watermark_initialized"`
	LastSeenMsgID        int64  `db:"last_seen_msg_id"`
	LastPolledAt         *int64 `db:"last_polled_at"`
	TargetDir            string `db:"target_dir"`
	MediaMode            string `db:"media_mode"`
	NamingTemplate       string `db:"naming_template"`
	FilterRulesJSON      string `db:"filter_rules_json"`
	UpdatedAt            int64  `db:"updated_at"`
}

type MediaGroup struct {
	ID           int64  `db:"id"`
	SourceID     int64  `db:"source_id"`
	PeerKey      string `db:"peer_key"`
	GroupedID    int64  `db:"grouped_id"`
	Origin       string `db:"origin"`
	MessagesJSON string `db:"messages_json"`
	FirstSeenAt  int64  `db:"first_seen_at"`
	LastSeenAt   int64  `db:"last_seen_at"`
}

type Counter struct {
	SourceID    int64 `db:"source_id"`
	SeasonYear  int64 `db:"season_year"`
	NextEpisode int64 `db:"next_episode"`
}

type ScanJob struct {
	ID              int64  `db:"id"`
	SourceID        int64  `db:"source_id"`
	Mode            string `db:"mode"`
	ParamsJSON      string `db:"params_json"`
	UpperBoundMsgID int64  `db:"upper_bound_msg_id"`
	CursorMsgID     int64  `db:"cursor_msg_id"`
	Status          string `db:"status"`
	ScannedCount    int64  `db:"scanned_count"`
	MatchedCount    int64  `db:"matched_count"`
	SkippedCount    int64  `db:"skipped_count"`
	ErrorMsg        string `db:"error_msg"`
	CreatedAt       int64  `db:"created_at"`
	UpdatedAt       int64  `db:"updated_at"`
}

type Batch struct {
	ID                int64  `db:"id"`
	Namespace         string `db:"namespace"`
	BatchDir          string `db:"batch_dir"`
	ManifestFilesJSON string `db:"manifest_files_json"`
	TaskIDsJSON       string `db:"task_ids_json"`
	Status            string `db:"status"`
	InterruptedReason string `db:"interrupted_reason"`
	CanContinue       bool   `db:"can_continue"`
	CreatedAt         int64  `db:"created_at"`
	UpdatedAt         int64  `db:"updated_at"`
}

type Task struct {
	ID                 int64   `db:"id"`
	AccountID          int64   `db:"account_id"`
	SourceID           int64   `db:"source_id"`
	ScanJobID          *int64  `db:"scan_job_id"`
	BatchID            *int64  `db:"batch_id"`
	AttemptID          int64   `db:"attempt_id"`
	PeerKey            string  `db:"peer_key"`
	MsgID              int64   `db:"msg_id"`
	GroupedID          int64   `db:"grouped_id"`
	PartIndex          int64   `db:"part_index"`
	PartTotal          int64   `db:"part_total"`
	TGFileUniqueID     string  `db:"tg_file_unique_id"`
	FileName           string  `db:"file_name"`
	FileSize           int64   `db:"file_size"`
	DurationSec        float64 `db:"duration_sec"`
	Width              int64   `db:"width"`
	Height             int64   `db:"height"`
	MIMEType           string  `db:"mime_type"`
	Caption            string  `db:"caption"`
	MsgDate            int64   `db:"msg_date"`
	TDLMsgJSON         string  `db:"tdl_msg_json"`
	SeasonYear         int64   `db:"season_year"`
	EpisodeNum         int64   `db:"episode_num"`
	DownloadVerifiedAt *int64  `db:"download_verified_at"`
	VerifiedSize       int64   `db:"verified_size"`
	VerifiedSHA256     string  `db:"verified_sha256"`
	PublishState       string  `db:"publish_state"`
	IntendedFinalPath  string  `db:"intended_final_path"`
	StagingPath        string  `db:"staging_path"`
	FinalPath          string  `db:"final_path"`
	Status             string  `db:"status"`
	PauseReason        string  `db:"pause_reason"`
	DownloadedBytes    int64   `db:"downloaded_bytes"`
	RetryCount         int64   `db:"retry_count"`
	ErrorCode          string  `db:"error_code"`
	ErrorMsg           string  `db:"error_msg"`
	NFOGenerated       bool    `db:"nfo_generated"`
	PosterGenerated    bool    `db:"poster_generated"`
	Priority           int64   `db:"priority"`
	CreatedAt          int64   `db:"created_at"`
	CompletedAt        *int64  `db:"completed_at"`
}

type Downloaded struct {
	ID             int64  `db:"id"`
	AccountID      int64  `db:"account_id"`
	PeerKey        string `db:"peer_key"`
	MsgID          int64  `db:"msg_id"`
	TGFileUniqueID string `db:"tg_file_unique_id"`
	FileSize       int64  `db:"file_size"`
	FileSHA256     string `db:"file_sha256"`
	FinalPath      string `db:"final_path"`
	CreatedAt      int64  `db:"created_at"`
}

type AuditLog struct {
	ID         int64  `db:"id"`
	Level      string `db:"level"`
	Category   string `db:"category"`
	SourceID   *int64 `db:"source_id"`
	TaskID     *int64 `db:"task_id"`
	Message    string `db:"message"`
	DetailJSON string `db:"detail_json"`
	CreatedAt  int64  `db:"created_at"`
}
