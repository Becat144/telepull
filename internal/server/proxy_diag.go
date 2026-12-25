package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

const (
	siteTestTimeout = 5 * time.Second
	ipInfoTimeout   = 5 * time.Second
	ipInfoCacheTTL  = 45 * time.Second
	ipInfoMaxBytes  = 64 << 10
)

type siteTestTarget struct {
	ID  string
	URL string
}

// 固定白名单探测目标，严禁接受任意 URL 防止 SSRF。
var siteTestAllowlist = map[string]siteTestTarget{
	"telegram":     {ID: "telegram", URL: "https://telegram.org/"},
	"telegram_api": {ID: "telegram_api", URL: "https://api.telegram.org/"},
	"google":       {ID: "google", URL: "https://www.google.com/generate_204"},
	"github":       {ID: "github", URL: "https://github.com/"},
}

var defaultIPInfoProviders = []string{
	"https://ipwho.is/",
	"https://ipinfo.io/json",
}

// 测试钩子（仅限同包单元测试覆盖网络地址）。
var (
	testSiteHTTPClientFactory func(proxyURL string, timeout time.Duration) *http.Client
	testIPInfoProviders       []string
)

type siteTestRequest struct {
	Target string `json:"target"`
}

type siteTestResponse struct {
	Target     string `json:"target"`
	OK         bool   `json:"ok"`
	RTTMS      int64  `json:"rtt_ms"`
	StatusCode int    `json:"status_code,omitempty"`
	Error      string `json:"error,omitempty"`
	CheckedAt  int64  `json:"checked_at"`
}

type ipInfoResponse struct {
	IP          string  `json:"ip,omitempty"`
	Country     string  `json:"country,omitempty"`
	CountryCode string  `json:"country_code,omitempty"`
	Region      string  `json:"region,omitempty"`
	City        string  `json:"city,omitempty"`
	ISP         string  `json:"isp,omitempty"`
	Org         string  `json:"org,omitempty"`
	ASN         string  `json:"asn,omitempty"`
	Timezone    string  `json:"timezone,omitempty"`
	Latitude    float64 `json:"latitude,omitempty"`
	Longitude   float64 `json:"longitude,omitempty"`
	CheckedAt   int64   `json:"checked_at"`
	Cached      bool    `json:"cached,omitempty"`
	Error       string  `json:"error,omitempty"`
}

type ipInfoCacheEntry struct {
	data      ipInfoResponse
	expiresAt time.Time
}

var ipInfoCache = struct {
	mu      sync.Mutex
	entries map[string]ipInfoCacheEntry
}{
	entries: make(map[string]ipInfoCacheEntry),
}

func newDiagHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	if testSiteHTTPClientFactory != nil {
		return testSiteHTTPClientFactory(proxyURL, timeout)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return proxy.DialViaProxy(ctx, proxyURL, addr, timeout)
		},
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) resolveActiveDiagProxy(ctx context.Context) (proxyURL string, release func(), cacheKey string, err error) {
	release = func() {}
	s.mu.RLock()
	prof := s.proxyProf
	extProxy := s.proxy
	mgr := s.proxyMgr
	s.mu.RUnlock()

	extHost := ""
	if prof.Mode == proxy.ModeExternal && prof.ExternalURL != "" {
		if u, uErr := url.Parse(prof.ExternalURL); uErr == nil {
			extHost = u.Host
		}
	}
	cacheKey = fmt.Sprintf("%p|%s|%s|%s", s, prof.Mode, prof.ActiveNodeID, extHost)

	switch prof.Mode {
	case proxy.ModeBuiltin:
		if mgr == nil {
			return "", release, cacheKey, errors.New("内置代理管理器未初始化")
		}
		lease, lErr := mgr.Acquire(ctx)
		if lErr != nil {
			return "", release, cacheKey, errors.New("内置代理尚未就绪")
		}
		return lease.URL, lease.Release, cacheKey, nil
	case proxy.ModeExternal:
		return extProxy, release, cacheKey, nil
	default:
		return "", release, cacheKey, nil
	}
}

func (s *Server) siteTestProxy(w http.ResponseWriter, r *http.Request) {
	var req siteTestRequest
	if err := decode(r, &req); err != nil {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, err.Error())
		return
	}
	key := strings.ToLower(strings.TrimSpace(req.Target))
	target, ok := siteTestAllowlist[key]
	if !ok {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, "不支持的测试目标")
		return
	}

	now := time.Now().Unix()
	proxyURL, release, _, err := s.resolveActiveDiagProxy(r.Context())
	if err != nil {
		respond(w, siteTestResponse{
			Target:    target.ID,
			OK:        false,
			Error:     err.Error(),
			CheckedAt: now,
		}, nil)
		return
	}
	defer release()

	ctx, cancel := context.WithTimeout(r.Context(), siteTestTimeout)
	defer cancel()

	client := newDiagHTTPClient(proxyURL, siteTestTimeout)
	if tr, ok := client.Transport.(*http.Transport); ok && tr != nil {
		defer tr.CloseIdleConnections()
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodHead, target.URL, nil)
	if err != nil {
		respond(w, siteTestResponse{
			Target:    target.ID,
			OK:        false,
			Error:     "构造测试请求失败",
			CheckedAt: now,
		}, nil)
		return
	}
	httpReq.Header.Set("User-Agent", "Mozilla/5.0")

	start := time.Now()
	resp, err := client.Do(httpReq)
	rtt := time.Since(start).Milliseconds()
	if err != nil {
		respond(w, siteTestResponse{
			Target:    target.ID,
			OK:        false,
			RTTMS:     rtt,
			Error:     "连接超时或被重置",
			CheckedAt: time.Now().Unix(),
		}, nil)
		return
	}
	_ = resp.Body.Close()

	respond(w, siteTestResponse{
		Target:     target.ID,
		OK:         resp.StatusCode > 0 && resp.StatusCode < 500,
		RTTMS:      rtt,
		StatusCode: resp.StatusCode,
		CheckedAt:  time.Now().Unix(),
	}, nil)
}

func (s *Server) ipInfoProxy(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")

	proxyURL, release, cacheKey, err := s.resolveActiveDiagProxy(r.Context())
	if err != nil {
		respond(w, ipInfoResponse{
			Error:     err.Error(),
			CheckedAt: time.Now().Unix(),
		}, nil)
		return
	}
	defer release()

	if !forceRefresh {
		ipInfoCache.mu.Lock()
		if entry, ok := ipInfoCache.entries[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
			cached := entry.data
			cached.Cached = true
			ipInfoCache.mu.Unlock()
			respond(w, cached, nil)
			return
		}
		ipInfoCache.mu.Unlock()
	}

	providers := defaultIPInfoProviders
	if len(testIPInfoProviders) > 0 {
		providers = testIPInfoProviders
	}

	client := newDiagHTTPClient(proxyURL, ipInfoTimeout)
	if tr, ok := client.Transport.(*http.Transport); ok && tr != nil {
		defer tr.CloseIdleConnections()
	}

	var lastErr error
	for _, endpoint := range providers {
		ctx, cancel := context.WithTimeout(r.Context(), ipInfoTimeout)
		info, qErr := fetchGeoIP(ctx, client, endpoint)
		cancel()
		if qErr == nil && info.IP != "" {
			info.CheckedAt = time.Now().Unix()
			ipInfoCache.mu.Lock()
			if len(ipInfoCache.entries) >= 32 {
				ipInfoCache.entries = make(map[string]ipInfoCacheEntry)
			}
			ipInfoCache.entries[cacheKey] = ipInfoCacheEntry{
				data:      info,
				expiresAt: time.Now().Add(ipInfoCacheTTL),
			}
			ipInfoCache.mu.Unlock()
			respond(w, info, nil)
			return
		}
		lastErr = qErr
	}

	errMsg := "出口 IP 查询失败，请稍后重试"
	if lastErr != nil {
		errMsg = redact.RedactString(lastErr.Error())
	}
	respond(w, ipInfoResponse{
		Error:     errMsg,
		CheckedAt: time.Now().Unix(),
	}, nil)
}

func fetchGeoIP(ctx context.Context, client *http.Client, endpoint string) (ipInfoResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ipInfoResponse{}, errors.New("GeoIP 请求无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tg-fnos-dl/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return ipInfoResponse{}, errors.New("无法连接 GeoIP 服务")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ipInfoResponse{}, fmt.Errorf("GeoIP 服务返回 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ipInfoMaxBytes))
	if err != nil {
		return ipInfoResponse{}, errors.New("读取 GeoIP 响应失败")
	}

	var raw struct {
		Success     *bool   `json:"success"`
		Message     string  `json:"message"`
		IP          string  `json:"ip"`
		Country     string  `json:"country"`
		CountryCode string  `json:"country_code"`
		Region      string  `json:"region"`
		City        string  `json:"city"`
		Org         string  `json:"org"`
		Loc         string  `json:"loc"`
		Latitude    float64 `json:"latitude"`
		Longitude   float64 `json:"longitude"`
		Connection  *struct {
			ASN int    `json:"asn"`
			Org string `json:"org"`
			ISP string `json:"isp"`
		} `json:"connection"`
		Timezone json.RawMessage `json:"timezone"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return ipInfoResponse{}, errors.New("解析 GeoIP 响应失败")
	}
	if raw.Success != nil && !*raw.Success {
		return ipInfoResponse{}, errors.New("GeoIP 服务返回失败")
	}

	out := ipInfoResponse{
		IP:          strings.TrimSpace(raw.IP),
		Country:     strings.TrimSpace(raw.Country),
		CountryCode: strings.TrimSpace(raw.CountryCode),
		Region:      strings.TrimSpace(raw.Region),
		City:        strings.TrimSpace(raw.City),
		Org:         strings.TrimSpace(raw.Org),
		Latitude:    raw.Latitude,
		Longitude:   raw.Longitude,
	}

	if raw.Connection != nil {
		if raw.Connection.ASN > 0 {
			out.ASN = fmt.Sprintf("AS%d", raw.Connection.ASN)
		}
		if raw.Connection.ISP != "" {
			out.ISP = strings.TrimSpace(raw.Connection.ISP)
		}
		if raw.Connection.Org != "" {
			out.Org = strings.TrimSpace(raw.Connection.Org)
		}
	}

	// ipinfo.io 格式兼容：country 为两字母代码，org 为 "AS16509 Amazon.com, Inc."，loc 为 "lat,lon"
	if out.CountryCode == "" && len(out.Country) == 2 {
		out.CountryCode = strings.ToUpper(out.Country)
	}
	if out.ASN == "" && strings.HasPrefix(strings.ToUpper(out.Org), "AS") {
		parts := strings.SplitN(out.Org, " ", 2)
		out.ASN = strings.ToUpper(parts[0])
		if len(parts) == 2 {
			orgName := strings.TrimSpace(parts[1])
			out.Org = orgName
			if out.ISP == "" {
				out.ISP = orgName
			}
		}
	}
	if out.ISP == "" {
		out.ISP = out.Org
	}
	if out.Latitude == 0 && out.Longitude == 0 && raw.Loc != "" {
		if coords := strings.SplitN(raw.Loc, ",", 2); len(coords) == 2 {
			if lat, err := strconv.ParseFloat(strings.TrimSpace(coords[0]), 64); err == nil {
				if lon, err := strconv.ParseFloat(strings.TrimSpace(coords[1]), 64); err == nil {
					out.Latitude = lat
					out.Longitude = lon
				}
			}
		}
	}

	// timezone 可能是字符串 ("Asia/Tokyo") 或对象 ({"id":"Asia/Tokyo"})
	if len(raw.Timezone) > 0 {
		var tzStr string
		if err := json.Unmarshal(raw.Timezone, &tzStr); err == nil {
			out.Timezone = strings.TrimSpace(tzStr)
		} else {
			var tzObj struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw.Timezone, &tzObj); err == nil {
				out.Timezone = strings.TrimSpace(tzObj.ID)
			}
		}
	}
	return out, nil
}
