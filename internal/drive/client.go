// Package drive 通过 Google Drive v3 与 Microsoft Graph 接口管理网盘中的视频文件。
package drive

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const setting = "google_drive"
const api = "https://www.googleapis.com/drive/v3/files"
const scope = "https://www.googleapis.com/auth/drive.file"

const (
	ProviderGoogle   = "google"
	ProviderOneDrive = "onedrive"
	ProviderWebDAV   = "webdav"
	ProviderS3       = "s3"
	// LocalDestination 表示任务显式覆盖为下载到本地 NAS（忽略订阅的网盘直传分配）。
	LocalDestination = "local"
)

// Account 保存单个网盘账号的授权凭据、云端目录与绑定的订阅来源。
type Account struct {
	ID        string  `json:"id"`
	Provider  string  `json:"provider"` // "google" | "onedrive" | "webdav" | "s3"
	RemoteID  string  `json:"remote_id,omitempty"`
	Email     string  `json:"email,omitempty"`
	ClientID  string  `json:"client_id,omitempty"`
	Secret    string  `json:"secret,omitempty"`
	Refresh   string  `json:"refresh,omitempty"`
	Folder    string  `json:"folder,omitempty"`
	Endpoint  string  `json:"endpoint,omitempty"`
	Region    string  `json:"region,omitempty"`
	Bucket    string  `json:"bucket,omitempty"`
	AccessKey string  `json:"access_key,omitempty"`
	SecretKey string  `json:"secret_key,omitempty"`
	Username  string  `json:"username,omitempty"`
	Password  string  `json:"password,omitempty"`
	PathStyle bool    `json:"path_style,omitempty"`
	Sources   []int64 `json:"sources,omitempty"`
}

func (a Account) FolderURL() string {
	if a.Folder == "" {
		return ""
	}
	switch a.Provider {
	case ProviderOneDrive:
		return "https://onedrive.live.com/"
	case ProviderGoogle:
		return "https://drive.google.com/drive/folders/" + a.Folder
	case ProviderWebDAV:
		return strings.TrimRight(a.Endpoint, "/")
	case ProviderS3:
		if a.Bucket == "" {
			return ""
		}
		folder := strings.Trim(a.Folder, "/")
		if folder == "" {
			return "s3://" + a.Bucket
		}
		return "s3://" + a.Bucket + "/" + folder
	default:
		return ""
	}
}

type Config struct {
	Cache    engine.StreamCache `json:"cache"`
	Accounts []Account          `json:"accounts"`
}

type ProviderInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	HasDefaultApp bool   `json:"has_default_app"`
	NeedsSecret   bool   `json:"needs_secret"`
}

func BindingKey(taskID int64) string { return fmt.Sprintf("%s%d", store.DriveBindingPrefix, taskID) }

// 任务领取与列表预览使用相同的订阅分配规则。
func (cfg Config) SourceDestination(sourceID int64) (string, error) {
	id := ""
	for _, account := range cfg.Accounts {
		if slices.Contains(account.Sources, sourceID) {
			if id != "" || account.ID == "" {
				return "", errors.New("订阅的网盘账号配置冲突")
			}
			id = account.ID
		}
	}
	return id, nil
}

// IsRemote 判断任务最终路径是否为云端地址而非本地磁盘路径。
func IsRemote(p string) bool {
	u, err := url.Parse(p)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "s3" || u.Scheme == "webdav" {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "drive.google.com" || host == "onedrive.live.com" || strings.HasSuffix(host, ".sharepoint.com")
}

// 构建时可通过 -ldflags -X 注入默认 OAuth 应用凭据，使管理台无需手动输入 Client ID / Secret。
var (
	builtinGoogleClientID     string
	builtinGoogleClientSecret string
	builtinOneDriveClientID   string
)

func DefaultCredentials(provider string) (clientID, secret string) {
	switch provider {
	case ProviderGoogle:
		id := os.Getenv("TG_FNOS_GOOGLE_CLIENT_ID")
		sec := os.Getenv("TG_FNOS_GOOGLE_CLIENT_SECRET")
		if id == "" {
			id = builtinGoogleClientID
		}
		if sec == "" {
			sec = builtinGoogleClientSecret
		}
		return id, sec
	case ProviderOneDrive:
		id := os.Getenv("TG_FNOS_ONEDRIVE_CLIENT_ID")
		if id == "" {
			id = builtinOneDriveClientID
		}
		return id, ""
	}
	return "", ""
}

func Providers() []ProviderInfo {
	gID, gSecret := DefaultCredentials(ProviderGoogle)
	mID, _ := DefaultCredentials(ProviderOneDrive)
	return []ProviderInfo{
		{ID: ProviderGoogle, Name: "Google Drive", HasDefaultApp: gID != "" && gSecret != "", NeedsSecret: true},
		{ID: ProviderOneDrive, Name: "OneDrive", HasDefaultApp: mID != "", NeedsSecret: false},
		{ID: ProviderWebDAV, Name: "WebDAV", HasDefaultApp: false, NeedsSecret: true},
		{ID: ProviderS3, Name: "S3 兼容存储", HasDefaultApp: false, NeedsSecret: true},
	}
}

func NewAccountID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// storeMu 保护配置的读-改-写流程，避免并发刷新令牌或更新账号互相覆盖。
var storeMu sync.Mutex

type Service struct {
	DB    *store.Store
	Key   []byte
	Proxy proxy.Provider
	// AllowInsecureLocalTest 仅允许开发/测试环境访问回环 HTTP 存储端点。
	AllowInsecureLocalTest bool
}

func (s Service) Load() (Config, error) {
	cfg := Config{Cache: engine.StreamCache{}.Defaults(), Accounts: []Account{}}
	row, e := s.DB.Setting(setting)
	if errors.Is(e, sql.ErrNoRows) {
		return cfg, nil
	}
	if e != nil {
		return cfg, e
	}
	if !row.Encrypted {
		return cfg, errors.New("Google Drive 配置未加密")
	}
	b, e := base64.StdEncoding.DecodeString(row.Value)
	if e != nil {
		return cfg, e
	}
	plain, e := config.Decrypt(s.Key, b)
	if e != nil {
		return cfg, e
	}
	defer clear(plain)
	if e = json.Unmarshal(plain, &cfg); e != nil {
		return cfg, e
	}
	if len(cfg.Accounts) == 0 {
		// 兼容旧的单账号配置结构（字段名为 Folder / Refresh / ClientID 等）。
		var legacy struct {
			ClientID string
			Secret   string
			Refresh  string
			Folder   string
			Sources  []int64
		}
		if e = json.Unmarshal(plain, &legacy); e != nil {
			return cfg, e
		}
		if legacy.Folder != "" {
			cfg.Accounts = []Account{{
				ID:       "legacy-google",
				Provider: ProviderGoogle,
				ClientID: legacy.ClientID,
				Secret:   legacy.Secret,
				Refresh:  legacy.Refresh,
				Folder:   legacy.Folder,
				Sources:  legacy.Sources,
			}}
		}
	}
	if cfg.Accounts == nil {
		cfg.Accounts = []Account{}
	}
	cfg.Cache = cfg.Cache.Defaults()
	return cfg, cfg.Cache.Validate()
}

func (s Service) Save(ctx context.Context, cfg Config) error {
	storeMu.Lock()
	defer storeMu.Unlock()
	return s.save(ctx, cfg)
}

// Update 在全局配置锁保护下执行读-改-写，避免与后台令牌刷新或设备登录落库互相覆盖。
func (s Service) Update(ctx context.Context, fn func(*Config) error) error {
	storeMu.Lock()
	defer storeMu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return err
	}
	if err := fn(&cfg); err != nil {
		return err
	}
	return s.save(ctx, cfg)
}

func (s Service) save(ctx context.Context, cfg Config) error {
	cfg.Cache = cfg.Cache.Defaults()
	if err := cfg.Cache.Validate(); err != nil {
		return err
	}
	if cfg.Accounts == nil {
		cfg.Accounts = []Account{}
	}
	b, e := json.Marshal(cfg)
	if e != nil {
		return e
	}
	defer clear(b)
	cipher, e := config.Encrypt(s.Key, b)
	if e != nil {
		return e
	}
	return s.DB.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: setting, Encrypted: true, Value: base64.StdEncoding.EncodeToString(cipher)})
	})
}

func (s Service) UpsertAccount(ctx context.Context, acc Account) (Account, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return Account{}, err
	}
	match := -1
	for i, existing := range cfg.Accounts {
		if acc.ID != "" && existing.ID == acc.ID {
			match = i
			break
		}
		if match < 0 && acc.RemoteID != "" && existing.Provider == acc.Provider && existing.RemoteID == acc.RemoteID {
			match = i
		}
	}
	if match >= 0 {
		old := cfg.Accounts[match]
		acc.ID = old.ID
		acc.Sources = old.Sources
		if acc.Folder == "" {
			acc.Folder = old.Folder
		}
		if acc.Provider == "" {
			acc.Provider = old.Provider
		}
		cfg.Accounts[match] = acc
	} else {
		if acc.ID == "" {
			if acc.ID, err = NewAccountID(); err != nil {
				return Account{}, err
			}
		}
		if acc.Provider == "" {
			acc.Provider = ProviderGoogle
		}
		cfg.Accounts = append(cfg.Accounts, acc)
	}
	if err := s.save(ctx, cfg); err != nil {
		return Account{}, err
	}
	if match >= 0 {
		return cfg.Accounts[match], nil
	}
	return cfg.Accounts[len(cfg.Accounts)-1], nil
}

func (s Service) UpdateRefresh(ctx context.Context, accountID, refresh string) error {
	storeMu.Lock()
	defer storeMu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return err
	}
	changed := false
	for i := range cfg.Accounts {
		if cfg.Accounts[i].ID == accountID && cfg.Accounts[i].Refresh != refresh {
			cfg.Accounts[i].Refresh = refresh
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.save(ctx, cfg)
}

// ReplaceAccount 按编号整体替换账号（包括目录与来源绑定），用于管理台编辑。
func (s Service) ReplaceAccount(ctx context.Context, acc Account) (Account, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return Account{}, err
	}
	if acc.ID == "" {
		return Account{}, errors.New("缺少账号编号")
	}
	for i := range cfg.Accounts {
		if cfg.Accounts[i].ID != acc.ID {
			continue
		}
		if acc.Sources == nil {
			acc.Sources = []int64{}
		}
		cfg.Accounts[i] = acc
		if err := s.save(ctx, cfg); err != nil {
			return Account{}, err
		}
		return acc, nil
	}
	return Account{}, sql.ErrNoRows
}

type client struct {
	http    *http.Client
	release func()
	acc     Account
	svc     *Service
	token   string
	expires time.Time
}

func (s Service) connect(ctx context.Context, acc Account) (*client, error) {
	lease, e := s.Proxy.Acquire(ctx)
	if e != nil {
		return nil, e
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if lease.URL != "" {
		p, e := url.Parse(lease.URL)
		if e != nil {
			lease.Release()
			return nil, errors.New("代理配置无效")
		}
		tr.Proxy = http.ProxyURL(p)
	}
	svc := s
	return &client{acc: acc, svc: &svc, release: lease.Release, http: &http.Client{Transport: tr, Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *client) close() { c.http.CloseIdleConnections(); c.release() }

func (c *client) saveRefresh(ctx context.Context, refresh string) error {
	if c.svc != nil && c.acc.ID != "" {
		return c.svc.UpdateRefresh(ctx, c.acc.ID, refresh)
	}
	return nil
}

func AuthURL(id, redirect, state string) string {
	return "https://accounts.google.com/o/oauth2/v2/auth?" + url.Values{"client_id": {id}, "redirect_uri": {redirect}, "scope": {scope}, "response_type": {"code"}, "access_type": {"offline"}, "prompt": {"consent"}, "state": {state}}.Encode()
}

func (c *client) authorize(ctx context.Context, form url.Values) error {
	if c.acc.Provider == ProviderOneDrive {
		return c.authorizeMicrosoft(ctx, form)
	}
	refreshFlow := form == nil
	if refreshFlow {
		if c.token != "" && time.Now().Before(c.expires) {
			return nil
		}
		if c.acc.Refresh == "" {
			return errors.New("Google 授权已失效，请重新登录")
		}
		form = url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.acc.Refresh}}
	}
	form.Set("client_id", c.acc.ClientID)
	if c.acc.Secret != "" {
		form.Set("client_secret", c.acc.Secret)
	}
	req, e := http.NewRequestWithContext(ctx, "POST", "https://oauth2.googleapis.com/token", bytes.NewBufferString(form.Encode()))
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, e := c.http.Do(req)
	if e != nil {
		return errors.New("无法连接 Google 授权服务，请检查代理")
	}
	defer resp.Body.Close()
	var data struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&data) != nil || data.Access == "" || data.Expires <= 0 {
		return errors.New("Google 授权失败，请检查凭据或重新授权")
	}
	c.token = data.Access
	c.expires = time.Now().Add(time.Duration(data.Expires-min(90, data.Expires/2)) * time.Second)
	if data.Refresh != "" && data.Refresh != c.acc.Refresh {
		if refreshFlow {
			if err := c.saveRefresh(ctx, data.Refresh); err != nil {
				return err
			}
		}
		c.acc.Refresh = data.Refresh
	}
	return nil
}

// Bind 通过授权码换取 Google 离线令牌并创建目标目录（兼容旧授权流程）。
func (s Service) Bind(ctx context.Context, acc Account, code, redirect string) (Account, error) {
	acc.Provider = ProviderGoogle
	c, e := s.connect(ctx, acc)
	if e != nil {
		return Account{}, e
	}
	defer c.close()
	if e = c.authorize(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}}); e != nil {
		return Account{}, e
	}
	if c.acc.Refresh == "" {
		return Account{}, errors.New("Google 未授予离线访问权限")
	}
	c.acc, e = c.finishDeviceAccount(ctx)
	return c.acc, e
}

// 不将含上传会话参数的 URL、响应正文或代理凭据写进任务错误。
func (c *client) request(ctx context.Context, method, target string, body []byte, span string, out any) (int, http.Header, error) {
	if e := c.authorize(ctx, nil); e != nil {
		return -1, nil, e
	}
	req, e := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if e != nil {
		return -1, nil, errors.New("网盘请求无效")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if span != "" {
		req.Header.Set("Content-Range", span)
		req.Header.Set("Content-Type", "application/octet-stream")
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return 0, nil, errors.New("网盘网络请求失败")
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status == 401 {
		c.token = ""
	}
	if status == 308 && span != "" {
		return status, resp.Header, nil
	}
	if status < 200 || status >= 300 {
		return status, nil, fmt.Errorf("网盘请求失败 (HTTP %d)", status)
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out) != nil {
		return 0, nil, errors.New("网盘响应无效")
	}
	return status, resp.Header, nil
}
