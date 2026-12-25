package drive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

const (
	googleCodeURL  = "https://oauth2.googleapis.com/device/code"
	googleTokenURL = "https://oauth2.googleapis.com/token"
	msOAuthBase    = "https://login.microsoftonline.com/common/oauth2/v2.0/"
	msDriveScope   = "offline_access https://graph.microsoft.com/Files.ReadWrite"
	deviceGrant    = "urn:ietf:params:oauth:grant-type:device_code"
)

// Device 只公开需显示给管理员的字段。设备凭据仅存于内存，不写入数据库或日志。
type Device struct {
	URL, Code  string
	Expires    time.Time
	Provider   string
	service    Service
	acc        Account
	deviceCode string
	interval   time.Duration
	started    atomic.Bool
}

type deviceResponse struct {
	VerificationURL string `json:"verification_url"`
	VerificationURI string `json:"verification_uri"`
	Code            string `json:"user_code"`
	DeviceCode      string `json:"device_code"`
	Interval        int    `json:"interval"`
	Expires         int    `json:"expires_in"`
	Access          string `json:"access_token"`
	Refresh         string `json:"refresh_token"`
	Error           string `json:"error"`
}

var (
	errDevicePending = errors.New("正在等待网盘登录")
	errDeviceSlow    = errors.New("需降低设备授权查询频率")
	errDeviceExpired = errors.New("网盘登录码已过期，请重新登录")
	errDeviceNetwork = errors.New("网盘授权服务暂时不可用，请检查网络和代理")
)

// 授权响应可能含令牌和客户端信息，只返回本地定义的错误。
func (c *client) deviceForm(ctx context.Context, endpoint string, form url.Values) (deviceResponse, error) {
	form.Set("client_id", c.acc.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return deviceResponse{}, errors.New("网盘授权请求无效")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return deviceResponse{}, ctx.Err()
		}
		return deviceResponse{}, errDeviceNetwork
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return deviceResponse{}, errDeviceNetwork
	}
	if resp.StatusCode == 429 {
		return deviceResponse{}, errDeviceSlow
	}
	var data deviceResponse
	if json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&data) != nil {
		return deviceResponse{}, errors.New("网盘授权响应无效")
	}
	switch data.Error {
	case "authorization_pending":
		return deviceResponse{}, errDevicePending
	case "slow_down":
		return deviceResponse{}, errDeviceSlow
	case "authorization_declined", "access_denied":
		return deviceResponse{}, errors.New("已拒绝网盘登录")
	case "expired_token", "code_expired":
		return deviceResponse{}, errDeviceExpired
	case "invalid_grant":
		return deviceResponse{}, errors.New("网盘授权已失效，请重新登录")
	}
	if data.Error != "" || resp.StatusCode != http.StatusOK {
		return deviceResponse{}, errors.New("网盘授权失败，请检查客户端类型、应用 ID 和权限")
	}
	return data, nil
}

func (s Service) StartDevice(ctx context.Context, acc Account) (*Device, error) {
	if acc.Provider == "" {
		acc.Provider = ProviderGoogle
	}
	if acc.ClientID == "" {
		acc.ClientID, acc.Secret = DefaultCredentials(acc.Provider)
	}
	endpoint, permission := googleCodeURL, scope
	switch acc.Provider {
	case ProviderGoogle:
		if acc.ClientID == "" {
			return nil, errors.New("尚未配置 Google 应用 ID")
		}
		if acc.Secret == "" {
			return nil, errors.New("请配置 Google 电视和受限输入设备客户端密钥")
		}
	case ProviderOneDrive:
		if acc.ClientID == "" {
			return nil, errors.New("尚未配置 OneDrive 应用 ID")
		}
		endpoint, permission = msOAuthBase+"devicecode", msDriveScope
		acc.Secret = ""
	default:
		return nil, errors.New("不支持的设备登录类型")
	}
	acc.Refresh = ""
	c, err := s.connect(ctx, acc)
	if err != nil {
		return nil, err
	}
	defer c.close()
	data, err := c.deviceForm(ctx, endpoint, url.Values{"scope": {permission}})
	if err != nil {
		return nil, err
	}
	link := data.VerificationURL
	if acc.Provider == ProviderOneDrive {
		link = data.VerificationURI
	}
	if !validDeviceLink(acc.Provider, link) || data.Code == "" || data.DeviceCode == "" || data.Expires <= 0 || data.Expires > 86400 || data.Interval < 0 || data.Interval > data.Expires {
		return nil, errors.New("网盘登录链接或设备码无效")
	}
	if data.Interval == 0 {
		data.Interval = 5
	}
	return &Device{URL: link, Code: data.Code, Expires: time.Now().Add(time.Duration(data.Expires) * time.Second), Provider: acc.Provider,
		service: s, acc: acc, deviceCode: data.DeviceCode, interval: time.Duration(data.Interval) * time.Second}, nil
}

func validDeviceLink(provider, raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Host)
	switch provider {
	case ProviderGoogle:
		return host == "www.google.com" || host == "google.com" || host == "accounts.google.com"
	case ProviderOneDrive:
		return host == "www.microsoft.com" || host == "microsoft.com" || host == "login.microsoftonline.com" || host == "login.live.com"
	default:
		return false
	}
}

// Wait 按提供方返回的间隔轮询。每次单独获取代理租约，等待用户操作时不占用代理。
func (d *Device) Wait(ctx context.Context) (Account, error) {
	if !d.started.CompareAndSwap(false, true) {
		return Account{}, errors.New("该登录码已在使用或已失效")
	}
	ctx, cancel := context.WithDeadline(ctx, d.Expires)
	defer cancel()
	delay := d.interval
	for {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			if !time.Now().Before(d.Expires) {
				return Account{}, errDeviceExpired
			}
			return Account{}, ctx.Err()
		case <-timer.C:
		}
		c, err := d.service.connect(ctx, d.acc)
		if err != nil {
			return Account{}, err
		}
		acc, err := d.poll(ctx, c)
		c.close()
		switch err {
		case errDevicePending:
			delay = d.interval
		case errDeviceSlow:
			d.interval += 5 * time.Second
			delay = d.interval
		case errDeviceNetwork:
			delay = max(d.interval, min(2*delay, time.Minute))
		default:
			return acc, err
		}
	}
}

func (d *Device) poll(ctx context.Context, c *client) (Account, error) {
	form := url.Values{"grant_type": {deviceGrant}, "device_code": {d.deviceCode}}
	if c.acc.Provider == ProviderOneDrive {
		if err := c.authorizeMicrosoft(ctx, form); err != nil {
			return Account{}, err
		}
	} else {
		if c.acc.Secret != "" {
			form.Set("client_secret", c.acc.Secret)
		}
		data, err := c.deviceForm(ctx, googleTokenURL, form)
		if err != nil {
			return Account{}, err
		}
		if err = c.acceptDeviceToken(ctx, data, false); err != nil {
			return Account{}, err
		}
	}
	if c.acc.Refresh == "" {
		return Account{}, errors.New("未获得网盘离线访问权限，请重新登录")
	}
	return c.finishDeviceAccount(ctx)
}

func (c *client) authorizeMicrosoft(ctx context.Context, form url.Values) error {
	refresh := form == nil
	if refresh {
		if c.token != "" && time.Now().Before(c.expires) {
			return nil
		}
		if c.acc.Refresh == "" {
			return errors.New("OneDrive 授权已失效，请重新登录")
		}
		form = url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.acc.Refresh}, "scope": {msDriveScope}}
	}
	if c.acc.Secret != "" {
		form.Set("client_secret", c.acc.Secret)
	}
	data, err := c.deviceForm(ctx, msOAuthBase+"token", form)
	if err != nil {
		return err
	}
	return c.acceptDeviceToken(ctx, data, refresh)
}

func (c *client) acceptDeviceToken(ctx context.Context, data deviceResponse, refresh bool) error {
	if data.Access == "" || data.Expires <= 0 || data.Expires > 7*86400 {
		return errors.New("网盘未返回有效的访问令牌")
	}
	if data.Refresh != "" && data.Refresh != c.acc.Refresh {
		if refresh {
			if err := c.saveRefresh(ctx, data.Refresh); err != nil {
				return err
			}
		}
		c.acc.Refresh = data.Refresh
	}
	c.token = data.Access
	c.expires = time.Now().Add(time.Duration(data.Expires-min(90, data.Expires/2)) * time.Second)
	return nil
}

func (c *client) finishDeviceAccount(ctx context.Context) (Account, error) {
	var remoteID, label, target string
	var meta []byte
	if c.acc.Provider == ProviderOneDrive {
		var info struct {
			ID    string
			Owner struct {
				User struct{ Email, DisplayName string }
			}
		}
		const graph = "https://graph.microsoft.com/v1.0/me/drive"
		if _, _, err := c.request(ctx, http.MethodGet, graph+"?$select=id,owner", nil, "", &info); err != nil {
			return Account{}, errors.New("无法读取 OneDrive 账号，请确认已启用云盘并授予文件权限")
		}
		remoteID, label = info.ID, info.Owner.User.Email
		if label == "" {
			label = info.Owner.User.DisplayName
		}
		target = graph + "/root/children"
		meta = []byte(`{"name":"TG 视频下载器","folder":{},"@microsoft.graph.conflictBehavior":"rename"}`)
	} else {
		var info struct {
			User struct{ PermissionID, EmailAddress string }
		}
		if _, _, err := c.request(ctx, http.MethodGet, "https://www.googleapis.com/drive/v3/about?fields=user(permissionId,emailAddress)", nil, "", &info); err != nil {
			return Account{}, errors.New("无法读取 Google Drive 账号，请确认已启用 Drive API")
		}
		remoteID, label = info.User.PermissionID, info.User.EmailAddress
		if remoteID == "" {
			remoteID = label
		}
		target = api
		meta = []byte(`{"name":"TG 视频下载器","mimeType":"application/vnd.google-apps.folder"}`)
	}
	if remoteID == "" {
		return Account{}, errors.New("无法识别网盘账号")
	}
	if c.acc.RemoteID != "" && remoteID != c.acc.RemoteID {
		return Account{}, errors.New("登录的网盘账号与原账号不一致")
	}
	c.acc.RemoteID, c.acc.Email = remoteID, label
	if c.acc.Folder == "" {
		var folder struct{ ID string }
		if _, _, err := c.request(ctx, http.MethodPost, target, meta, "", &folder); err != nil {
			return Account{}, errors.New("创建云端目录失败，请检查文件权限")
		}
		if folder.ID == "" || strings.ContainsAny(folder.ID, "/\\?#%") || folder.ID == "." || folder.ID == ".." || c.acc.Provider != ProviderOneDrive && !validID.MatchString(folder.ID) {
			return Account{}, errors.New("云端目录编号无效")
		}
		c.acc.Folder = folder.ID
	}
	return c.acc, nil
}
