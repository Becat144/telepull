package proxy

// Mode 定义下载器的代理运行模式。
type Mode string

const (
	ModeDirect   Mode = "direct"
	ModeExternal Mode = "external"
	ModeBuiltin  Mode = "builtin"
)

// Valid 判断 Mode 是否合法。
func (m Mode) Valid() bool {
	return m == ModeDirect || m == ModeExternal || m == ModeBuiltin
}

// Protocol 定义支持的节点协议类型。
type Protocol string

const (
	ProtocolVLESS       Protocol = "vless"
	ProtocolVMess       Protocol = "vmess"
	ProtocolTrojan      Protocol = "trojan"
	ProtocolShadowsocks Protocol = "shadowsocks"
	ProtocolHysteria2   Protocol = "hysteria2"
	ProtocolAnyTLS      Protocol = "anytls"
	ProtocolSOCKS5      Protocol = "socks5"
	ProtocolHTTP        Protocol = "http"
	ProtocolHTTPS       Protocol = "https"
)

// Valid 判断 Protocol 是否在第一阶段支持列表中。
func (p Protocol) Valid() bool {
	switch p {
	case ProtocolVLESS, ProtocolVMess, ProtocolTrojan,
		ProtocolShadowsocks, ProtocolHysteria2, ProtocolAnyTLS,
		ProtocolSOCKS5, ProtocolHTTP, ProtocolHTTPS:
		return true
	default:
		return false
	}
}

// FetchMode 定义订阅拉取方式。
const (
	FetchModeDirect       = "direct"
	FetchModeCurrentProxy = "current_proxy"
)

// ImportFormat 定义导入内容格式提示。
type ImportFormat string

const (
	ImportFormatAuto      ImportFormat = "auto"
	ImportFormatURI       ImportFormat = "uri"
	ImportFormatLines     ImportFormat = "lines"
	ImportFormatBase64    ImportFormat = "base64"
	ImportFormatClashYAML ImportFormat = "clash_yaml"
)

// CurrentSchemaVersion 是当前持久化结构版本。
const CurrentSchemaVersion = 1

// DefaultCoreName 是第一阶段默认内置代理核心名称。
const DefaultCoreName = "sing-box"

// Profile 保存加密持久化的代理模式与当前选择。
// 运行时随机端口和临时认证信息不得写入 Profile。
type Profile struct {
	SchemaVersion int    `json:"schema_version"`
	Revision      uint64 `json:"revision"`
	Mode          Mode   `json:"mode"`
	ActiveNodeID  string `json:"active_node_id,omitempty"`
	Core          string `json:"core"`
	ListenPort    uint16 `json:"listen_port,omitempty"`
	ExternalURL   string `json:"external_url,omitempty"`
}

// DefaultProfile 返回默认直连配置。
func DefaultProfile() Profile {
	return Profile{
		SchemaVersion: CurrentSchemaVersion,
		Mode:          ModeDirect,
		Core:          DefaultCoreName,
	}
}

// Catalog 保存加密持久化的节点与订阅目录。
type Catalog struct {
	SchemaVersion int            `json:"schema_version"`
	Nodes         []Node         `json:"nodes"`
	Subscriptions []Subscription `json:"subscriptions"`
}

// DefaultCatalog 返回空目录。
func DefaultCatalog() Catalog {
	return Catalog{
		SchemaVersion: CurrentSchemaVersion,
		Nodes:         []Node{},
		Subscriptions: []Subscription{},
	}
}

// FindNode 按节点 ID 查找节点。
func (c Catalog) FindNode(id string) (Node, bool) {
	for _, n := range c.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

// Node 表示经过结构化校验的代理节点。
// 不使用任意 map[string]any 存储核心配置。
type Node struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Protocol       Protocol   `json:"protocol"`
	Server         string     `json:"server"`
	Port           uint16     `json:"port"`
	SubscriptionID string     `json:"subscription_id,omitempty"`
	Auth           NodeAuth   `json:"auth"`
	TLS            TLSOptions `json:"tls"`
	Transport      Transport  `json:"transport"`
	Cipher         string     `json:"cipher,omitempty"`
	Flow           string     `json:"flow,omitempty"`
	ServerPorts    []string   `json:"server_ports,omitempty"`
	HopInterval    string     `json:"hop_interval,omitempty"`
	ObfsType       string     `json:"obfs_type,omitempty"`
	ObfsPassword   string     `json:"obfs_password,omitempty"`
	RemovedFromSub bool       `json:"removed_from_sub,omitempty"`
	CreatedAt      int64      `json:"created_at"`
	UpdatedAt      int64      `json:"updated_at"`
}

// NodeAuth 保存节点认证信息（仅在加密存储与内存中存在）。
type NodeAuth struct {
	UUID     string `json:"uuid,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	AlterID  int    `json:"alter_id,omitempty"`
}

// TLSOptions 保存 TLS / Reality 安全参数。
type TLSOptions struct {
	Enabled     bool     `json:"enabled"`
	Insecure    bool     `json:"insecure,omitempty"`
	ServerName  string   `json:"server_name,omitempty"`
	ALPN        []string `json:"alpn,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	RealityKey  string   `json:"reality_key,omitempty"`
	ShortID     string   `json:"short_id,omitempty"`
}

// Transport 保存传输层参数。
type Transport struct {
	Type        string `json:"type,omitempty"`
	Path        string `json:"path,omitempty"`
	Host        string `json:"host,omitempty"`
	ServiceName string `json:"service_name,omitempty"`
}

// NodeSummary 是可安全返回给前端 API / WebSocket / 审计日志的脱敏节点摘要。
type NodeSummary struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Protocol       Protocol `json:"protocol"`
	Server         string   `json:"server"`
	Port           uint16   `json:"port"`
	SubscriptionID string   `json:"subscription_id,omitempty"`
	TLSEnabled     bool     `json:"tls_enabled"`
	RealityEnabled bool     `json:"reality_enabled,omitempty"`
	TransportType  string   `json:"transport_type,omitempty"`
	RemovedFromSub bool     `json:"removed_from_sub,omitempty"`
	HasAuth        bool     `json:"has_auth"`
	CreatedAt      int64    `json:"created_at"`
	UpdatedAt      int64    `json:"updated_at"`
}

// Summary 返回脱敏后的节点摘要。
func (n Node) Summary() NodeSummary {
	hasAuth := n.Auth.UUID != "" || n.Auth.Username != "" || n.Auth.Password != ""
	transport := n.Transport.Type
	if transport == "" {
		transport = "tcp"
	}
	return NodeSummary{
		ID:             n.ID,
		Name:           n.Name,
		Protocol:       n.Protocol,
		Server:         n.Server,
		Port:           n.Port,
		SubscriptionID: n.SubscriptionID,
		TLSEnabled:     n.TLS.Enabled,
		RealityEnabled: n.TLS.RealityKey != "",
		TransportType:  transport,
		RemovedFromSub: n.RemovedFromSub,
		HasAuth:        hasAuth,
		CreatedAt:      n.CreatedAt,
		UpdatedAt:      n.UpdatedAt,
	}
}

// SubscriptionUserInfo 保存标准 Subscription-Userinfo 响应头解析出的流量与到期信息。
type SubscriptionUserInfo struct {
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
	Total    int64 `json:"total"`
	Expire   int64 `json:"expire,omitempty"`
}

// Subscription 保存订阅配置（完整 URL 仅在加密持久化结构中保存）。
type Subscription struct {
	ID                 string                `json:"id"`
	Name               string                `json:"name"`
	URL                string                `json:"url"`
	Enabled            bool                  `json:"enabled"`
	FetchMode          string                `json:"fetch_mode"`
	UpdateIntervalHour int                   `json:"update_interval_hour"`
	LastAttemptAt      int64                 `json:"last_attempt_at"`
	LastSuccessAt      int64                 `json:"last_success_at"`
	LastErrorCode      string                `json:"last_error_code,omitempty"`
	UserInfo           *SubscriptionUserInfo `json:"user_info,omitempty"`
}

// SubscriptionSummary 是可安全返回给前端的脱敏订阅摘要，不包含完整 URL。
type SubscriptionSummary struct {
	ID                 string                `json:"id"`
	Name               string                `json:"name"`
	Host               string                `json:"host"`
	Enabled            bool                  `json:"enabled"`
	FetchMode          string                `json:"fetch_mode"`
	UpdateIntervalHour int                   `json:"update_interval_hour"`
	LastAttemptAt      int64                 `json:"last_attempt_at"`
	LastSuccessAt      int64                 `json:"last_success_at"`
	LastErrorCode      string                `json:"last_error_code,omitempty"`
	UserInfo           *SubscriptionUserInfo `json:"user_info,omitempty"`
}

// ImportResult 表示节点导入或订阅解析结果。
type ImportResult struct {
	Nodes    []Node        `json:"nodes"`
	Rejected []ImportIssue `json:"rejected"`
	Warnings []ImportIssue `json:"warnings"`
}

// ImportIssue 仅返回行号、错误码及安全描述，绝不包含原始分享链接。
type ImportIssue struct {
	Line    int    `json:"line"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// State 表示内置代理核心的生命周期状态。
type State string

const (
	StateDisabled  State = "disabled"
	StateStarting  State = "starting"
	StateRunning   State = "running"
	StateSwitching State = "switching"
	StateStopping  State = "stopping"
	StateBackoff   State = "backoff"
	StateFailed    State = "failed"
)

// Status 是可安全对外暴露的运行时状态快照（无任何凭据或临时端口）。
type Status struct {
	Mode              Mode   `json:"mode"`
	State             State  `json:"state"`
	CoreName          string `json:"core_name"`
	CoreVersion       string `json:"core_version,omitempty"`
	ActiveNodeID      string `json:"active_node_id,omitempty"`
	ActiveNodeName    string `json:"active_node_name,omitempty"`
	Revision          uint64 `json:"revision"`
	Generation        uint64 `json:"generation"`
	ActiveLeases      int64  `json:"active_leases"`
	RetiringInstances int    `json:"retiring_instances"`
	RestartCount      int    `json:"restart_count"`
	MemoryBytes       int64  `json:"memory_bytes,omitempty"`
	LastErrorCode     string `json:"last_error_code,omitempty"`
	LastErrorMessage  string `json:"last_error_message,omitempty"`
	StartedAt         int64  `json:"started_at,omitempty"`
	NextRetryAt       int64  `json:"next_retry_at,omitempty"`
	ExternalHost      string `json:"external_host,omitempty"`
	ExternalHasAuth   bool   `json:"external_has_auth,omitempty"`
}

// NodeTestResult 对应设计文档 13.2 的分层测活结果。
type NodeTestResult struct {
	NodeID         string `json:"node_id"`
	CoreReady      bool   `json:"core_ready"`
	ProxyOK        bool   `json:"proxy_ok"`
	TelegramHTTPOK bool   `json:"telegram_http_ok"`
	DCOK           bool   `json:"dc_ok"`
	RPCChecked     bool   `json:"rpc_checked"`
	RPCOK          bool   `json:"rpc_ok"`
	RTTMS          int64  `json:"rtt_ms"`
	ErrorCode      string `json:"error_code,omitempty"`
	ErrorMessage   string `json:"error_message,omitempty"`
	CheckedAt      int64  `json:"checked_at"`
}
