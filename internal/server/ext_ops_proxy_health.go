package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/cloudproto"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/sysmetrics"
)

// Wave 2D-Server：#40 WebDAV/S3 直传、#41/#42 代理自动切换与优选、
// #44/#45 完整性巡检与自动补档、#49 系统健康监控、#50 异常自愈。

const (
	proxyFailoverKey    = "proxy_failover_v1"
	proxyRankingKey     = "proxy_ranking_v1"
	repairPolicyKey     = "repair_policy_v1"
	healthThresholdsKey = "health_thresholds_v1"
	wave2dRuntimeKey    = "wave2d_ops"
	wave2dHealthKey     = "wave2d_health"
)

// ---------- #40 WebDAV / S3 直传 ----------

type driveStorageInput struct {
	Provider   string  `json:"provider"`
	Email      string  `json:"email"`
	Username   string  `json:"username"`
	Password   string  `json:"password"`
	Endpoint   string  `json:"endpoint"`
	Region     string  `json:"region"`
	Bucket     string  `json:"bucket"`
	AccessKey    string  `json:"access_key"`
	SecretKey    string  `json:"secret_key"`
	KeepSecret   bool    `json:"keep_secret"`
	KeepPassword bool    `json:"keep_password"`
	Folder       string  `json:"folder"`
	PathStyle  bool    `json:"path_style"`
	Sources    []int64 `json:"sources"`
	AccountID  string  `json:"account_id"`
}

// driveStorageAccountView 输出不含任何凭据的账号展示字段。
func driveStorageAccountView(acc drive.Account) M {
	srcIDs := acc.Sources
	if srcIDs == nil {
		srcIDs = []int64{}
	}
	return M{
		"id": acc.ID, "provider": acc.Provider, "email": acc.Email,
		"folder": acc.Folder, "folder_url": acc.FolderURL(), "sources": srcIDs,
		"endpoint": acc.Endpoint, "region": acc.Region, "bucket": acc.Bucket,
		"access_key": acc.AccessKey, "username": acc.Username, "path_style": acc.PathStyle,
		"has_secret": acc.Password != "" || acc.SecretKey != "" || acc.Refresh != "",
	}
}

// driveProbeHTTPClient 构造走当前代理出口的探测客户端。
func (s *Server) driveProbeHTTPClient(ctx context.Context) (*http.Client, func(), error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	release := func() {}
	s.mu.RLock()
	mgr := s.proxyMgr
	s.mu.RUnlock()
	if mgr != nil {
		lease, err := mgr.Acquire(ctx)
		if err != nil {
			return nil, release, err
		}
		if lease != nil {
			if lease.Release != nil {
				release = lease.Release
			}
			if lease.URL != "" {
				pu, err := url.Parse(lease.URL)
				if err != nil {
					release()
					return nil, func() {}, errors.New("代理配置无效")
				}
				tr.Proxy = http.ProxyURL(pu)
			}
		}
	}
	hc := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	return hc, func() { hc.CloseIdleConnections(); release() }, nil
}

func (s *Server) probeDriveStorage(w http.ResponseWriter, r *http.Request) {
	var req driveStorageInput
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	svc := s.driveService()
	acc := drive.Account{
		Provider: req.Provider, Email: req.Email, Endpoint: strings.TrimSpace(req.Endpoint),
		Region: strings.TrimSpace(req.Region), Bucket: strings.TrimSpace(req.Bucket),
		AccessKey: strings.TrimSpace(req.AccessKey), SecretKey: req.SecretKey,
		Username: strings.TrimSpace(req.Username), Password: req.Password,
		Folder: req.Folder, PathStyle: req.PathStyle,
	}
	// 编辑既有账号时允许沿用已保存的凭据。
	if req.AccountID != "" {
		cfg, err := svc.Load()
		if err != nil {
			fail(w, 400, err)
			return
		}
		found := false
		for _, existing := range cfg.Accounts {
			if existing.ID != req.AccountID {
				continue
			}
			found = true
			if acc.Provider == "" {
				acc.Provider = existing.Provider
			}
			if acc.Endpoint == "" {
				acc.Endpoint = existing.Endpoint
			}
			if acc.Username == "" {
				acc.Username = existing.Username
			}
			if acc.Bucket == "" {
				acc.Bucket = existing.Bucket
			}
			if acc.Region == "" {
				acc.Region = existing.Region
			}
			if acc.Folder == "" {
				acc.Folder = existing.Folder
			}
			if acc.Password == "" {
				acc.Password = existing.Password
			}
			if acc.SecretKey == "" {
				acc.SecretKey = existing.SecretKey
			}
			if acc.AccessKey == "" {
				acc.AccessKey = existing.AccessKey
			}
			acc.Refresh = existing.Refresh
			acc.ClientID = existing.ClientID
			acc.Secret = existing.Secret
			break
		}
		if !found {
			fail(w, 404, errors.New("未找到指定的网盘账号"))
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	switch acc.Provider {
	case drive.ProviderWebDAV, drive.ProviderS3:
		hc, cleanup, err := s.driveProbeHTTPClient(ctx)
		if err != nil {
			respond(w, M{"ok": false, "capabilities": []string{}, "upload_mode": "", "detail": "代理不可用：" + err.Error()}, nil)
			return
		}
		defer cleanup()
		allowLocal := s.cfg.AppEnv == "development"
		var adapter cloudproto.Adapter
		if acc.Provider == drive.ProviderWebDAV {
			adapter, err = cloudproto.NewWebDAVClient(cloudproto.WebDAVConfig{
				Endpoint: acc.Endpoint, Folder: strings.Trim(acc.Folder, "/"),
				Username: acc.Username, Password: acc.Password,
				AllowInsecureLocalTest: allowLocal,
				ReadbackVerification: true, HTTPClient: hc,
			})
		} else {
			if acc.Region == "" {
				acc.Region = "us-east-1"
			}
			adapter, err = cloudproto.NewS3Client(cloudproto.S3Config{
				Endpoint: acc.Endpoint, Region: acc.Region, Bucket: acc.Bucket,
				AccessKey: acc.AccessKey, SecretKey: acc.SecretKey, PathStyle: acc.PathStyle,
				AllowInsecureLocalTest: allowLocal, HTTPClient: hc,
			})
		}
		if err != nil {
			respond(w, M{"ok": false, "capabilities": []string{}, "upload_mode": "", "detail": err.Error()}, nil)
			return
		}
		result, err := adapter.Probe(ctx)
		if err != nil {
			respond(w, M{"ok": false, "capabilities": []string{}, "upload_mode": "", "detail": err.Error()}, nil)
			return
		}
		respond(w, result, nil)
	case drive.ProviderGoogle:
		if acc.Refresh == "" {
			respond(w, M{"ok": false, "capabilities": []string{}, "upload_mode": "resumable", "detail": "请先完成 Google 设备登录授权"}, nil)
			return
		}
		if _, err := svc.GoogleQuota(ctx, acc); err != nil {
			respond(w, M{"ok": false, "capabilities": []string{}, "upload_mode": "resumable", "detail": err.Error()}, nil)
			return
		}
		respond(w, M{"ok": true, "capabilities": []string{"resumable_upload", "quota"}, "upload_mode": "resumable", "detail": "Google Drive 授权与配额查询正常"}, nil)
	case drive.ProviderOneDrive:
		if acc.Refresh == "" {
			respond(w, M{"ok": false, "capabilities": []string{}, "upload_mode": "upload_session", "detail": "请先完成 OneDrive 设备登录授权"}, nil)
			return
		}
		respond(w, M{"ok": true, "capabilities": []string{"upload_session"}, "upload_mode": "upload_session", "detail": "OneDrive 已授权，上传时将再次验证"}, nil)
	default:
		fail(w, 400, errors.New("不支持的网盘类型"))
	}
}

// validateStorageSources 校验订阅绑定合法性（存在、不重复、未被其他账号占用）。
func (s *Server) validateStorageSources(cfg drive.Config, selfID string, sources []int64) ([]int64, error) {
	all, err := s.db.AllSources()
	if err != nil {
		return nil, err
	}
	valid := make(map[int64]bool, len(all))
	for _, src := range all {
		valid[src.ID] = true
	}
	usedByOther := map[int64]bool{}
	for _, other := range cfg.Accounts {
		if other.ID == selfID {
			continue
		}
		for _, sid := range other.Sources {
			usedByOther[sid] = true
		}
	}
	seen := map[int64]bool{}
	out := make([]int64, 0, len(sources))
	for _, sid := range sources {
		if seen[sid] {
			return nil, errors.New("订阅分配存在重复项，请刷新后重试")
		}
		seen[sid] = true
		if !valid[sid] {
			return nil, errors.New("所选订阅不存在或已删除，请刷新订阅列表")
		}
		if usedByOther[sid] {
			return nil, fmt.Errorf("订阅（ID: %d）已绑定到其他网盘账号，请先解绑后再分配", sid)
		}
		out = append(out, sid)
	}
	return out, nil
}

// storageAccountFromInput 校验并组装 WebDAV/S3 账号。
func storageAccountFromInput(req driveStorageInput, existing *drive.Account, allowLocalHTTP bool) (drive.Account, error) {
	acc := drive.Account{
		Provider: req.Provider, Email: strings.TrimSpace(req.Email),
		Endpoint: strings.TrimSpace(req.Endpoint), Region: strings.TrimSpace(req.Region),
		Bucket: strings.TrimSpace(req.Bucket), AccessKey: strings.TrimSpace(req.AccessKey),
		SecretKey: req.SecretKey, Username: strings.TrimSpace(req.Username),
		Password: req.Password, Folder: req.Folder, PathStyle: req.PathStyle,
	}
	if existing != nil {
		acc.ID = existing.ID
		if acc.Provider == "" {
			acc.Provider = existing.Provider
		}
		if acc.Provider != existing.Provider {
			return acc, errors.New("不允许修改账号的存储类型")
		}
		if acc.Email == "" {
			acc.Email = existing.Email
		}
		if acc.Endpoint == "" {
			acc.Endpoint = existing.Endpoint
		}
		if acc.Username == "" {
			acc.Username = existing.Username
		}
		if acc.Bucket == "" {
			acc.Bucket = existing.Bucket
		}
		if acc.Region == "" {
			acc.Region = existing.Region
		}
		if acc.AccessKey == "" {
			acc.AccessKey = existing.AccessKey
		}
		if acc.Folder == "" {
			acc.Folder = existing.Folder
		}
		if !req.PathStyle && existing.PathStyle {
			acc.PathStyle = existing.PathStyle
		}
	}
	switch acc.Provider {
	case drive.ProviderWebDAV:
		if acc.Endpoint == "" {
			return acc, errors.New("WebDAV 必须填写端点地址")
		}
		if acc.Username == "" {
			return acc, errors.New("WebDAV 必须填写用户名")
		}
		if acc.Password == "" {
			if (req.KeepSecret || req.KeepPassword) && existing != nil && existing.Password != "" {
				acc.Password = existing.Password
			} else {
				return acc, errors.New("WebDAV 必须填写密码")
			}
		}
		if acc.Folder == "" {
			acc.Folder = "/"
		}
	case drive.ProviderS3:
		if acc.Endpoint == "" || acc.Bucket == "" {
			return acc, errors.New("S3 必须填写端点地址与 Bucket")
		}
		if acc.AccessKey == "" {
			return acc, errors.New("S3 必须填写 Access Key")
		}
		if acc.SecretKey == "" {
			if req.KeepSecret && existing != nil && existing.SecretKey != "" {
				acc.SecretKey = existing.SecretKey
			} else {
				return acc, errors.New("S3 必须填写 Secret Key")
			}
		}
		if acc.Region == "" {
			acc.Region = "us-east-1"
		}
	default:
		return acc, errors.New("此接口仅支持 WebDAV 与 S3 账号，OAuth 网盘请使用设备登录")
	}
	if _, err := cloudproto.ValidateEndpoint(acc.Endpoint, allowLocalHTTP); err != nil {
		return acc, err
	}
	return acc, nil
}

func (s *Server) createDriveStorageAccount(w http.ResponseWriter, r *http.Request) {
	var req driveStorageInput
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	acc, err := storageAccountFromInput(req, nil, s.cfg.AppEnv == "development")
	if err != nil {
		fail(w, 400, err)
		return
	}
	svc := s.driveService()
	cfg, err := svc.Load()
	if err != nil {
		fail(w, 400, err)
		return
	}
	sources, err := s.validateStorageSources(cfg, "", req.Sources)
	if err != nil {
		fail(w, 400, err)
		return
	}
	acc.Sources = sources
	saved, err := svc.UpsertAccount(r.Context(), acc)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"account": driveStorageAccountView(saved)}, nil)
}

func (s *Server) putDriveStorageAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req driveStorageInput
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	svc := s.driveService()
	cfg, err := svc.Load()
	if err != nil {
		fail(w, 400, err)
		return
	}
	var existing *drive.Account
	for i := range cfg.Accounts {
		if cfg.Accounts[i].ID == id {
			existing = &cfg.Accounts[i]
			break
		}
	}
	if existing == nil {
		fail(w, 404, errors.New("未找到指定的网盘账号"))
		return
	}
	acc, err := storageAccountFromInput(req, existing, s.cfg.AppEnv == "development")
	if err != nil {
		fail(w, 400, err)
		return
	}
	sources := req.Sources
	if sources == nil {
		sources = existing.Sources
	}
	validated, err := s.validateStorageSources(cfg, id, sources)
	if err != nil {
		fail(w, 400, err)
		return
	}
	acc.Sources = validated
	saved, err := svc.ReplaceAccount(r.Context(), acc)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"account": driveStorageAccountView(saved)}, nil)
}

// ---------- #41 / #42 代理自动切换与优选 ----------

type proxyFailoverConfig struct {
	Enabled          bool     `json:"enabled"`
	CandidateNodeIDs []string `json:"candidate_node_ids"`
	FailureThreshold int64    `json:"failure_threshold"`
	CooldownSec      int64    `json:"cooldown_sec"`
	AutoFailback     bool     `json:"auto_failback"`
	LastSwitchAt     int64    `json:"last_switch_at"`
	LastReason       string   `json:"last_reason"`
}

func defaultProxyFailover() proxyFailoverConfig {
	return proxyFailoverConfig{CandidateNodeIDs: []string{}, FailureThreshold: 3, CooldownSec: 600, AutoFailback: true}
}

type proxyRankingConfig struct {
	Enabled         bool  `json:"enabled"`
	AutoApply       bool  `json:"auto_apply"`
	MonthlyBudgetMB int64 `json:"monthly_budget_mb"`
	IntervalMin     int64 `json:"interval_min"`
	LastProbeAt     int64 `json:"last_probe_at"`
}

func defaultProxyRanking() proxyRankingConfig {
	return proxyRankingConfig{MonthlyBudgetMB: 500, IntervalMin: 30}
}

func (s *Server) loadProxyFailover() (proxyFailoverConfig, error) {
	cfg := defaultProxyFailover()
	if err := s.db.AppSettingJSON(proxyFailoverKey, &cfg); err != nil {
		return cfg, err
	}
	if cfg.CandidateNodeIDs == nil {
		cfg.CandidateNodeIDs = []string{}
	}
	if cfg.FailureThreshold < 1 {
		cfg.FailureThreshold = 3
	}
	if cfg.CooldownSec < 60 {
		cfg.CooldownSec = 600
	}
	return cfg, nil
}

func (s *Server) loadProxyRanking() (proxyRankingConfig, error) {
	cfg := defaultProxyRanking()
	if err := s.db.AppSettingJSON(proxyRankingKey, &cfg); err != nil {
		return cfg, err
	}
	if cfg.IntervalMin < 5 {
		cfg.IntervalMin = 30
	}
	if cfg.MonthlyBudgetMB < 0 {
		cfg.MonthlyBudgetMB = 0
	}
	return cfg, nil
}

func (s *Server) saveProxySetting(ctx context.Context, key string, v any) error {
	return s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: key, Value: mustJSON(v)})
	})
}

func (s *Server) getProxyFailover(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.loadProxyFailover()
	respond(w, cfg, err)
}

func (s *Server) putProxyFailover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled          bool     `json:"enabled"`
		CandidateNodeIDs []string `json:"candidate_node_ids"`
		FailureThreshold int64    `json:"failure_threshold"`
		CooldownSec      int64    `json:"cooldown_sec"`
		AutoFailback     bool     `json:"auto_failback"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.FailureThreshold < 1 || req.FailureThreshold > 100 {
		fail(w, 400, errors.New("失败阈值必须在 1 到 100 之间"))
		return
	}
	if req.CooldownSec < 60 {
		fail(w, 400, errors.New("切换冷却时间不能低于 60 秒"))
		return
	}
	s.mu.RLock()
	cat := s.proxyCat
	s.mu.RUnlock()
	seen := map[string]bool{}
	for _, id := range req.CandidateNodeIDs {
		if seen[id] {
			fail(w, 400, errors.New("候选节点存在重复项"))
			return
		}
		seen[id] = true
		if _, ok := cat.FindNode(id); !ok {
			fail(w, 400, errors.New("候选节点不存在或已删除，请刷新节点列表"))
			return
		}
	}
	cfg, err := s.loadProxyFailover()
	if err != nil {
		fail(w, 400, err)
		return
	}
	cfg.Enabled = req.Enabled
	cfg.CandidateNodeIDs = req.CandidateNodeIDs
	cfg.FailureThreshold = req.FailureThreshold
	cfg.CooldownSec = req.CooldownSec
	cfg.AutoFailback = req.AutoFailback
	if cfg.CandidateNodeIDs == nil {
		cfg.CandidateNodeIDs = []string{}
	}
	if err := s.saveProxySetting(r.Context(), proxyFailoverKey, cfg); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, cfg, nil)
}

func (s *Server) listProxyFailoverEvents(w http.ResponseWriter, r *http.Request) {
	items, err := s.db.ListProxyFailoverEvents(100)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.ProxyFailoverEvent{}
	}
	respond(w, M{"items": items}, nil)
}

// wave2dSwitchNode 在内置节点之间平滑切换；绝不降级为直连。
func (s *Server) wave2dSwitchNode(ctx context.Context, nodeID, reason string) error {
	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()
	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	mgr := s.proxyMgr
	s.mu.RUnlock()
	if curProf.ActiveNodeID == nodeID {
		return nil
	}
	if _, ok := curCat.FindNode(nodeID); !ok {
		return proxy.ErrNodeNotFound
	}
	next := curProf
	next.Mode = proxy.ModeBuiltin
	next.ActiveNodeID = nodeID
	next.Revision++
	persist := func(p proxy.Profile, c proxy.Catalog) error {
		return proxy.SaveState(ctx, s.db, s.cfg.SecretKey, p, c)
	}
	if mgr != nil {
		if err := mgr.Apply(ctx, next, curCat, persist); err != nil {
			return err
		}
	} else if err := persist(next, curCat); err != nil {
		return err
	}
	s.mu.Lock()
	s.proxyProf = next
	_ = s.setProxy("")
	s.mu.Unlock()
	_ = s.db.AddProxyFailoverEvent(ctx, store.ProxyFailoverEvent{
		FromNodeID: curProf.ActiveNodeID, ToNodeID: nodeID, Reason: reason,
	})
	cfg, err := s.loadProxyFailover()
	if err == nil {
		cfg.LastSwitchAt = time.Now().Unix()
		cfg.LastReason = reason
		_ = s.saveProxySetting(ctx, proxyFailoverKey, cfg)
	}
	if s.proxyReady() {
		s.triggerBindAsync()
	}
	return nil
}

// wave2dOpsRuntime 保存后台探测的并发保护与失败计数。
type wave2dOpsRuntime struct {
	probing   atomic.Bool
	failCount int
}

func (s *Server) wave2dOps() *wave2dOpsRuntime {
	v, _ := s.extState.LoadOrStore(wave2dRuntimeKey, &wave2dOpsRuntime{})
	return v.(*wave2dOpsRuntime)
}

// monthStart 返回本地时区当月起点，用于探针流量预算核算。
func monthStart(now time.Time) int64 {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Unix()
}

// proxyNodeScores 依据时间窗内样本计算 50% 可靠性 + 30% 延迟 + 20% 吞吐评分。
func (s *Server) proxyNodeScores(configRev int64) ([]M, error) {
	now := time.Now()
	samples, err := s.db.ListNodeSamplesSince(configRev, now.Add(-6*time.Hour).Unix())
	if err != nil {
		return nil, err
	}
	type agg struct {
		total, ok      int64
		rttSum         int64
		bpsSum, bpsCnt int64
		lastAt         int64
	}
	byNode := map[string]*agg{}
	for _, sm := range samples {
		a := byNode[sm.NodeID]
		if a == nil {
			a = &agg{}
			byNode[sm.NodeID] = a
		}
		a.total++
		if sm.At > a.lastAt {
			a.lastAt = sm.At
		}
		if sm.OK {
			a.ok++
			a.rttSum += sm.RTTMS
		}
		if sm.ProbeBPS > 0 {
			a.bpsSum += sm.ProbeBPS
			a.bpsCnt++
		}
	}
	s.mu.RLock()
	cat := s.proxyCat
	active := s.proxyProf.ActiveNodeID
	s.mu.RUnlock()
	out := make([]M, 0, len(cat.Nodes))
	for _, n := range cat.Nodes {
		a := byNode[n.ID]
		view := M{"node_id": n.ID, "name": n.Name, "protocol": string(n.Protocol), "server": n.Server, "active": n.ID == active}
		if a == nil || a.total == 0 {
			view["score"] = 0.0
			view["samples"] = int64(0)
			view["insufficient_data"] = true
			view["eligible"] = false
			view["reason"] = "暂无探测样本"
			out = append(out, view)
			continue
		}
		reliability := float64(a.ok) / float64(a.total)
		latency := 0.0
		avgRTT := int64(0)
		if a.ok > 0 {
			avgRTT = a.rttSum / a.ok
			latency = math.Max(0, 1-float64(avgRTT)/1500)
		}
		throughput := 0.5
		avgBPS := int64(0)
		if a.bpsCnt > 0 {
			avgBPS = a.bpsSum / a.bpsCnt
			throughput = math.Min(1, float64(avgBPS)/float64(25<<20))
		}
		score := math.Round(1000*(0.5*reliability+0.3*latency+0.2*throughput)) / 10
		eligible := a.total >= 3 && reliability >= 0.6
		view["score"] = score
		view["reliability_score"] = reliability
		view["latency_score"] = latency
		view["throughput_score"] = throughput
		view["rtt_ms"] = avgRTT
		view["probe_bps"] = avgBPS
		view["samples"] = a.total
		view["sample_count"] = a.total
		view["insufficient_data"] = a.total < 3
		view["eligible"] = eligible
		view["updated_at"] = a.lastAt
		if !eligible {
			view["reason"] = "样本不足或成功率过低"
		}
		out = append(out, view)
	}
	best := -1
	bestScore := -1.0
	for i, view := range out {
		if eligible, _ := view["eligible"].(bool); !eligible {
			continue
		}
		if score, _ := view["score"].(float64); score > bestScore {
			best, bestScore = i, score
		}
	}
	if best >= 0 {
		out[best]["recommended"] = true
	}
	return out, nil
}

func (s *Server) proxyRankingView() (M, error) {
	cfg, err := s.loadProxyRanking()
	if err != nil {
		return nil, err
	}
	used, err := s.db.SumNodeSampleBytesSince(monthStart(time.Now()))
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	rev := int64(s.proxyProf.Revision)
	s.mu.RUnlock()
	scores, err := s.proxyNodeScores(rev)
	if err != nil {
		return nil, err
	}
	return M{
		"enabled": cfg.Enabled, "auto_apply": cfg.AutoApply,
		"monthly_budget_mb": cfg.MonthlyBudgetMB, "used_budget_bytes": used,
		"interval_min": cfg.IntervalMin, "scores": scores,
	}, nil
}

func (s *Server) getProxyRanking(w http.ResponseWriter, r *http.Request) {
	view, err := s.proxyRankingView()
	respond(w, view, err)
}

func (s *Server) putProxyRanking(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled         bool  `json:"enabled"`
		AutoApply       bool  `json:"auto_apply"`
		MonthlyBudgetMB int64 `json:"monthly_budget_mb"`
		IntervalMin     int64 `json:"interval_min"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.MonthlyBudgetMB < 0 || req.MonthlyBudgetMB > 102400 {
		fail(w, 400, errors.New("每月探针流量预算无效"))
		return
	}
	if req.IntervalMin < 5 || req.IntervalMin > 1440 {
		fail(w, 400, errors.New("探测间隔必须在 5 到 1440 分钟之间"))
		return
	}
	cfg, err := s.loadProxyRanking()
	if err != nil {
		fail(w, 400, err)
		return
	}
	cfg.Enabled, cfg.AutoApply = req.Enabled, req.AutoApply
	cfg.MonthlyBudgetMB, cfg.IntervalMin = req.MonthlyBudgetMB, req.IntervalMin
	if err := s.saveProxySetting(r.Context(), proxyRankingKey, cfg); err != nil {
		fail(w, 400, err)
		return
	}
	view, err := s.proxyRankingView()
	respond(w, view, err)
}

func (s *Server) probeProxyRanking(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SpeedTest bool `json:"speed_test"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	cfg, err := s.loadProxyRanking()
	if err != nil {
		fail(w, 400, err)
		return
	}
	used, err := s.db.SumNodeSampleBytesSince(monthStart(time.Now()))
	if err != nil {
		fail(w, 400, err)
		return
	}
	if cfg.MonthlyBudgetMB > 0 && used >= cfg.MonthlyBudgetMB<<20 {
		view, err := s.proxyRankingView()
		respond(w, view, err)
		return
	}
	rt := s.wave2dOps()
	if !rt.probing.CompareAndSwap(false, true) {
		fail(w, 409, errors.New("已有节点探测正在进行，请稍候"))
		return
	}
	go func() {
		defer rt.probing.Store(false)
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
		defer cancel()
		s.wave2dProbeNodes(ctx, req.SpeedTest)
	}()
	view, err := s.proxyRankingView()
	respond(w, view, err)
}

// wave2dProbeNodes 逐个探测内置节点并记录样本；speedTest 仅对活动节点执行有界测速。
func (s *Server) wave2dProbeNodes(ctx context.Context, speedTest bool) {
	s.mu.RLock()
	cat := s.proxyCat
	prof := s.proxyProf
	mgr := s.proxyMgr
	s.mu.RUnlock()
	if mgr == nil || len(cat.Nodes) == 0 {
		return
	}
	cfg, err := s.loadProxyRanking()
	if err != nil {
		return
	}
	budget := cfg.MonthlyBudgetMB << 20
	used, _ := s.db.SumNodeSampleBytesSince(monthStart(time.Now()))
	const probeBytes = 4096
	for _, n := range cat.Nodes {
		if ctx.Err() != nil {
			return
		}
		if cfg.MonthlyBudgetMB > 0 && used >= budget {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		res := mgr.TestNode(pctx, n, proxy.ProbeOptions{Timeout: 10 * time.Second})
		cancel()
		sample := store.NodeSample{
			NodeID: n.ID, ConfigRev: int64(prof.Revision), At: time.Now().Unix(),
			OK: res.DCOK, RTTMS: res.RTTMS, Bytes: probeBytes,
		}
		used += probeBytes
		if speedTest && n.ID == prof.ActiveNodeID && res.DCOK {
			if cfg.MonthlyBudgetMB == 0 || used+(10<<20) <= budget {
				if extra, bps := s.wave2dActiveSpeedTest(ctx); extra > 0 {
					sample.Bytes += extra
					sample.ProbeBPS = bps
					used += extra
				}
			}
		}
		_ = s.db.AddNodeSample(ctx, sample)
	}
	cfg.LastProbeAt = time.Now().Unix()
	_ = s.saveProxySetting(ctx, proxyRankingKey, cfg)
	if cfg.Enabled && cfg.AutoApply {
		s.wave2dAutoApplyRanking(ctx)
	}
}

// wave2dActiveSpeedTest 经活动代理出口执行有界测速，返回消耗字节与速率。
func (s *Server) wave2dActiveSpeedTest(ctx context.Context) (int64, int64) {
	s.mu.RLock()
	mgr := s.proxyMgr
	s.mu.RUnlock()
	if mgr == nil {
		return 0, 0
	}
	lease, err := mgr.Acquire(ctx)
	if err != nil || lease == nil {
		return 0, 0
	}
	defer func() {
		if lease.Release != nil {
			lease.Release()
		}
	}()
	res := tdl.SpeedTest(ctx, lease.URL)
	return res.Bytes, res.SpeedBPS
}

// wave2dAutoApplyRanking 在评分显著领先时自动切换到推荐节点，绝不降级为直连。
func (s *Server) wave2dAutoApplyRanking(ctx context.Context) {
	s.mu.RLock()
	prof := s.proxyProf
	rev := int64(prof.Revision)
	s.mu.RUnlock()
	if prof.Mode != proxy.ModeBuiltin {
		return
	}
	scores, err := s.proxyNodeScores(rev)
	if err != nil {
		return
	}
	var bestID string
	bestScore, activeScore := -1.0, 0.0
	for _, view := range scores {
		score, _ := view["score"].(float64)
		if active, _ := view["active"].(bool); active {
			activeScore = score
		}
		if recommended, _ := view["recommended"].(bool); recommended {
			bestID, _ = view["node_id"].(string)
			bestScore = score
		}
	}
	if bestID == "" || bestID == prof.ActiveNodeID || bestScore < activeScore+10 {
		return
	}
	_ = s.wave2dSwitchNode(ctx, bestID, "自动优选：评分领先当前节点")
}

// wave2dFailoverLoop 周期检查内置代理健康，连续失败达阈值后按候选顺序切换。
func (s *Server) wave2dFailoverLoop() {
	defer s.wg.Done()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		cfg, err := s.loadProxyFailover()
		if err != nil || !cfg.Enabled || len(cfg.CandidateNodeIDs) == 0 {
			continue
		}
		s.mu.RLock()
		prof := s.proxyProf
		mgr := s.proxyMgr
		cat := s.proxyCat
		s.mu.RUnlock()
		if mgr == nil || prof.Mode != proxy.ModeBuiltin {
			continue
		}
		rt := s.wave2dOps()
		st := mgr.Status()
		healthy := st.State == proxy.StateRunning || st.State == proxy.StateSwitching
		if healthy {
			rt.failCount = 0
			// 自动回切：首选候选恢复且已过冷却期。
			if cfg.AutoFailback && len(cfg.CandidateNodeIDs) > 0 &&
				prof.ActiveNodeID != cfg.CandidateNodeIDs[0] &&
				time.Now().Unix()-cfg.LastSwitchAt >= cfg.CooldownSec {
				first := cfg.CandidateNodeIDs[0]
				if node, ok := cat.FindNode(first); ok {
					ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
					res := mgr.TestNode(ctx, node, proxy.ProbeOptions{Timeout: 10 * time.Second})
					cancel()
					if res.DCOK {
						_ = s.wave2dSwitchNode(s.ctx, first, "自动回切首选节点")
					}
				}
			}
			continue
		}
		rt.failCount++
		if int64(rt.failCount) < cfg.FailureThreshold {
			continue
		}
		if time.Now().Unix()-cfg.LastSwitchAt < cfg.CooldownSec {
			continue
		}
		switched := false
		for _, id := range cfg.CandidateNodeIDs {
			if s.ctx.Err() != nil {
				return
			}
			if id == prof.ActiveNodeID {
				continue
			}
			node, ok := cat.FindNode(id)
			if !ok {
				continue
			}
			ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
			res := mgr.TestNode(ctx, node, proxy.ProbeOptions{Timeout: 10 * time.Second})
			cancel()
			if !res.DCOK {
				continue
			}
			if err := s.wave2dSwitchNode(s.ctx, id, fmt.Sprintf("连续 %d 次健康检查失败，自动切换", rt.failCount)); err == nil {
				rt.failCount = 0
				switched = true
				break
			}
		}
		if !switched {
			// 候选全部不可用时保持现状并记录事件，绝不降级为直连。
			_ = s.db.AddProxyFailoverEvent(s.ctx, store.ProxyFailoverEvent{
				FromNodeID: prof.ActiveNodeID, ToNodeID: "", Reason: "候选节点全部探测失败，保持当前节点",
			})
			rt.failCount = 0
		}
	}
}

// wave2dRankingLoop 按配置间隔执行后台探测。
func (s *Server) wave2dRankingLoop() {
	defer s.wg.Done()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		cfg, err := s.loadProxyRanking()
		if err != nil || !cfg.Enabled {
			continue
		}
		if time.Now().Unix()-cfg.LastProbeAt < cfg.IntervalMin*60 {
			continue
		}
		rt := s.wave2dOps()
		if !rt.probing.CompareAndSwap(false, true) {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
		s.wave2dProbeNodes(ctx, false)
		cancel()
		rt.probing.Store(false)
	}
}

// ---------- #44 定期文件完整性检查 ----------

// wave2dCheckFile 对单个文件执行 stat/大小/SHA256 校验，返回六种检查状态之一。
func wave2dCheckFile(a store.Asset, mode string, maxMBps float64) (state string, observedSize int64, observedSHA, reason string) {
	info, err := os.Lstat(a.FinalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing", 0, "", "文件已不存在"
		}
		return "inaccessible", 0, "", "文件无法访问：" + err.Error()
	}
	if !info.Mode().IsRegular() {
		return "inaccessible", 0, "", "路径不是常规文件"
	}
	observedSize = info.Size()
	hasBaseline := a.Size > 0 || a.SHA256 != ""
	if a.Size > 0 && observedSize != a.Size {
		return "size_mismatch", observedSize, "", fmt.Sprintf("大小与基线不符：期望 %d，实际 %d", a.Size, observedSize)
	}
	if mode == "full" {
		if a.SHA256 == "" {
			if !hasBaseline {
				return "no_baseline", observedSize, "", "缺少大小与摘要基线，无法完整校验"
			}
			return "healthy", observedSize, "", ""
		}
		sum, err := wave2dHashFileLimited(a.FinalPath, maxMBps)
		if err != nil {
			return "inaccessible", observedSize, "", "读取文件失败：" + err.Error()
		}
		observedSHA = sum
		if !strings.EqualFold(sum, a.SHA256) {
			return "hash_mismatch", observedSize, sum, "SHA256 与基线不符"
		}
		return "healthy", observedSize, sum, ""
	}
	if !hasBaseline {
		return "no_baseline", observedSize, "", "缺少大小与摘要基线，无法快速校验"
	}
	return "healthy", observedSize, "", ""
}

// wave2dHashFileLimited 流式计算 SHA256；maxMBps>0 时按块间隔限速，避免巡检抢占下载带宽。
func wave2dHashFileLimited(path string, maxMBps float64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var pause time.Duration
	if maxMBps > 0 {
		pause = time.Duration(float64(len(buf)) / (maxMBps * (1 << 20)) * float64(time.Second))
	}
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
		if pause > 0 {
			time.Sleep(pause)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Server) runIntegrityCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode    string  `json:"mode"`
		RootDir string  `json:"root_dir"`
		MaxMBps float64 `json:"max_mbps"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	switch req.Mode {
	case "", "quick":
		req.Mode = "quick"
	case "full":
	default:
		fail(w, 400, errors.New("巡检模式仅支持 quick 或 full"))
		return
	}
	if req.MaxMBps < 0 || req.MaxMBps > 10000 {
		fail(w, 400, errors.New("限速必须在 0..10000 MB/s 之间"))
		return
	}
	root := ""
	if req.RootDir != "" {
		var err error
		if root, err = config.ValidateAllowedPath(req.RootDir, s.cfg.AllowedRoots); err != nil {
			fail(w, 400, err)
			return
		}
	}
	assets, err := s.db.ListAssets()
	if err != nil {
		fail(w, 400, err)
		return
	}
	accountID := s.extAccountID()
	runID := uuid.NewString()
	checked := 0
	seenIdentity := map[[2]int64]string{}
	for _, a := range assets {
		if r.Context().Err() != nil {
			break
		}
		if a.AccountID != accountID || a.FinalPath == "" || drive.IsRemote(a.FinalPath) {
			continue
		}
		if a.State == "trashed" {
			continue
		}
		if root != "" {
			rel, err := filepath.Rel(root, a.FinalPath)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
		}
		// 同一 (device,inode) 只实际读盘一次，硬链接复用结论。
		ident, identErr := store.IdentifyFile(a.FinalPath)
		var state, observedSHA, reason string
		var observedSize int64
		key := [2]int64{ident.Device, ident.Inode}
		if identErr == nil && key != [2]int64{} {
			if prev, ok := seenIdentity[key]; ok {
				state = prev
				reason = "与同 inode 文件共用检查结论"
				if info, err := os.Lstat(a.FinalPath); err == nil {
					observedSize = info.Size()
				}
			}
		}
		if state == "" {
			state, observedSize, observedSHA, reason = wave2dCheckFile(a, req.Mode, req.MaxMBps)
			if identErr == nil && key != [2]int64{} {
				seenIdentity[key] = state
			}
		}
		if err := s.db.SaveAssetCheck(r.Context(), store.AssetCheck{
			AssetID: a.ID, Version: a.FileVersion, RunID: runID, Mode: req.Mode,
			State: state, ObservedSize: observedSize, ObservedSHA256: observedSHA, Reason: reason,
		}); err != nil {
			fail(w, 400, err)
			return
		}
		checked++
	}
	summary, err := s.db.AssetCheckSummary()
	respond(w, M{"run_id": runID, "checked": checked, "summary": summary}, err)
}

func (s *Server) listIntegrityResults(w http.ResponseWriter, r *http.Request) {
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	switch state {
	case "", "healthy", "missing", "size_mismatch", "hash_mismatch", "inaccessible", "no_baseline":
	default:
		fail(w, 400, errors.New("检查状态无效"))
		return
	}
	limit, offset := pagination(r)
	if limit > 200 {
		limit = 200
	}
	items, total, err := s.db.ListAssetChecksPage(state, limit, offset)
	if err != nil {
		fail(w, 400, err)
		return
	}
	accountID := s.extAccountID()
	views := make([]M, 0, len(items))
	for _, c := range items {
		a, err := s.db.GetAsset(c.AssetID)
		if err != nil || a.AccountID != accountID {
			continue
		}
		views = append(views, M{
			"asset_id": c.AssetID, "version": c.Version, "run_id": c.RunID, "state": c.State,
			"checked_at": c.CheckedAt, "observed_size": c.ObservedSize, "expected_size": a.Size,
			"observed_sha256": c.ObservedSHA256, "reason": c.Reason,
			"file_name": filepath.Base(a.FinalPath), "path": a.FinalPath,
			"size": a.Size, "file_size": a.Size, "source_id": a.SourceID,
		})
	}
	summary, err := s.db.AssetCheckSummary()
	respond(w, M{"items": views, "total": total, "summary": summary}, err)
}

// ---------- #45 自动补档 ----------

type repairPolicyConfig struct {
	Mode       string `json:"mode"`
	DailyLimit int64  `json:"daily_limit"`
}

func defaultRepairPolicy() repairPolicyConfig {
	return repairPolicyConfig{Mode: "notify_only", DailyLimit: 5}
}

func (s *Server) loadRepairPolicy() (repairPolicyConfig, error) {
	cfg := defaultRepairPolicy()
	if err := s.db.AppSettingJSON(repairPolicyKey, &cfg); err != nil {
		return cfg, err
	}
	switch cfg.Mode {
	case "notify_only", "missing_only", "missing_and_corrupt":
	default:
		cfg.Mode = "notify_only"
	}
	if cfg.DailyLimit < 0 || cfg.DailyLimit > 1000 {
		cfg.DailyLimit = 5
	}
	return cfg, nil
}

func (s *Server) getRepairPolicy(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.loadRepairPolicy()
	respond(w, cfg, err)
}

func (s *Server) putRepairPolicy(w http.ResponseWriter, r *http.Request) {
	var req repairPolicyConfig
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	switch req.Mode {
	case "notify_only", "missing_only", "missing_and_corrupt":
	default:
		fail(w, 400, errors.New("补档模式仅支持 notify_only、missing_only 或 missing_and_corrupt"))
		return
	}
	if req.DailyLimit < 0 || req.DailyLimit > 1000 {
		fail(w, 400, errors.New("每日补档上限必须在 0..1000 之间"))
		return
	}
	err := s.saveProxySetting(r.Context(), repairPolicyKey, req)
	respond(w, req, err)
}

// repairRecordView 输出补档记录并附带资产路径信息。
func (s *Server) repairRecordView(rp store.Repair) M {
	v := M{
		"id": rp.ID, "asset_id": rp.AssetID, "expected_sha256": rp.ExpectedSHA256,
		"generation": rp.Generation, "task_id": rp.TaskID, "state": rp.State, "status": rp.State,
		"attempt": rp.Attempt, "reason": rp.Reason, "error_msg": rp.Reason,
		"created_at": rp.CreatedAt, "updated_at": rp.UpdatedAt,
	}
	if rp.NextAt > 0 {
		v["next_at"] = rp.NextAt
	} else {
		v["next_at"] = nil
	}
	if a, err := s.db.GetAsset(rp.AssetID); err == nil {
		v["file_name"] = filepath.Base(a.FinalPath)
		v["path"] = a.FinalPath
	}
	return v
}

func (s *Server) listRepairRecords(w http.ResponseWriter, r *http.Request) {
	limit, offset := pagination(r)
	if limit > 200 {
		limit = 200
	}
	items, total, err := s.db.ListRepairs(limit, offset)
	if err != nil {
		fail(w, 400, err)
		return
	}
	accountID := s.extAccountID()
	views := make([]M, 0, len(items))
	for _, rp := range items {
		if a, err := s.db.GetAsset(rp.AssetID); err != nil || a.AccountID != accountID {
			continue
		}
		views = append(views, s.repairRecordView(rp))
	}
	respond(w, M{"items": views, "total": total}, nil)
}

// wave2dLocalRestore 优先从同账号同 SHA256 的健康本地副本恢复文件，成功后更新版本并取消待补档。
func (s *Server) wave2dLocalRestore(ctx context.Context, a store.Asset) bool {
	if a.SHA256 == "" || a.Size <= 0 || a.FinalPath == "" {
		return false
	}
	copies, err := s.db.SameContentAssets(a.AccountID, a.Size, a.SHA256, a.ID)
	if err != nil {
		return false
	}
	for _, c := range copies {
		if c.FinalPath == "" || drive.IsRemote(c.FinalPath) {
			continue
		}
		if sum, err := w2cHashFile(c.FinalPath, c.Size); err != nil || !strings.EqualFold(sum, a.SHA256) {
			continue
		}
		if _, err := config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots); err != nil {
			return false
		}
		if err := wave2dCopyVerified(c.FinalPath, a.FinalPath, a.SHA256); err != nil {
			continue
		}
		info, err := os.Lstat(a.FinalPath)
		if err != nil {
			return false
		}
		ident, _ := store.IdentifyFile(a.FinalPath)
		err = s.db.Write(ctx, func(tx *store.Tx) error {
			if err := tx.MarkAssetState(a.ID, "healthy", a.FinalPath, info.Size(), info.ModTime().UnixNano(), ident.Device, ident.Inode); err != nil {
				return err
			}
			if err := tx.BumpAssetVersion(a.ID); err != nil {
				return err
			}
			return tx.CancelPendingRepairs(a.ID, "已从本地健康副本恢复")
		})
		return err == nil
	}
	return false
}

// wave2dCopyVerified 复制文件并复核 SHA256，失败时清理半成品。
func wave2dCopyVerified(src, dst, expectedSHA string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".repair.tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err = out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	info, err := os.Lstat(tmp)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if sum, err := w2cHashFile(tmp, info.Size()); err != nil || !strings.EqualFold(sum, expectedSHA) {
		os.Remove(tmp)
		return errors.New("副本摘要校验失败")
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Server) createRepairRecords(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AssetIDs []int64 `json:"asset_ids"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	policy, err := s.loadRepairPolicy()
	if err != nil {
		fail(w, 400, err)
		return
	}
	accountID := s.extAccountID()
	targets := make([]store.Asset, 0, len(req.AssetIDs))
	latestChecks, _, err := s.db.ListAssetChecksPage("", 200, 0)
	if err != nil {
		fail(w, 400, err)
		return
	}
	latestStateOf := func(assetID int64) string {
		for _, c := range latestChecks {
			if c.AssetID == assetID {
				return c.State
			}
		}
		return ""
	}
	if len(req.AssetIDs) > 0 {
		for _, id := range req.AssetIDs {
			a, err := s.db.GetAsset(id)
			if err != nil || a.AccountID != accountID {
				continue
			}
			targets = append(targets, a)
		}
	} else {
		seen := map[int64]bool{}
		for _, c := range latestChecks {
			if seen[c.AssetID] {
				continue
			}
			seen[c.AssetID] = true
			switch c.State {
			case "missing", "size_mismatch", "hash_mismatch":
			default:
				continue
			}
			if a, err := s.db.GetAsset(c.AssetID); err == nil && a.AccountID == accountID {
				targets = append(targets, a)
			}
		}
	}
	created, localRestored, excludedSkipped := 0, 0, 0
	items := make([]M, 0, len(targets))
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	for _, a := range targets {
		excluded, _ := s.db.HasRetentionExclusion(a.AccountID, a.PeerKey, a.MsgID)
		if a.Kind == "external" || excluded || IsAssetStreaming(a.ID) {
			excludedSkipped++
			continue
		}
		latestState := latestStateOf(a.ID)
		if latestState == "missing" || latestState == "size_mismatch" || latestState == "hash_mismatch" {
			if policy.Mode == "missing_only" && latestState != "missing" {
				continue
			}
			if s.wave2dLocalRestore(r.Context(), a) {
				localRestored++
				continue
			}
		}
		var record *store.Repair
		err := s.db.Write(r.Context(), func(tx *store.Tx) error {
			if _, err := tx.ActiveRepair(a.ID); err == nil {
				return nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			count, err := tx.RepairCountToday(dayStart)
			if err != nil {
				return err
			}
			if count >= policy.DailyLimit {
				return nil
			}
			rp := &store.Repair{
				AssetID: a.ID, ExpectedSHA256: a.SHA256, Generation: a.FileVersion,
				State: "waiting", Reason: "仅通知模式：等待人工处理",
			}
			if policy.Mode != "notify_only" && a.Kind != "external" {
				fileName, fileSize, tgUID := filepath.Base(a.FinalPath), a.Size, ""
				if t, err := tx.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID); err == nil {
					if t.FileName != "" {
						fileName = t.FileName
					}
					if t.FileSize > 0 {
						fileSize = t.FileSize
					}
					tgUID = t.TGFileUniqueID
				}
				taskID, err := tx.RequeueRepairSource(a.AccountID, a.PeerKey, a.MsgID, fileName, fileSize, tgUID, a.SHA256)
				if err != nil {
					rp.State = "waiting"
					rp.Reason = "重建下载任务失败：" + err.Error()
				} else {
					rp.TaskID = taskID
					rp.State = "pending"
					rp.Reason = "已重建强制覆盖下载任务"
				}
			}
			if err := tx.InsertRepair(rp); err != nil {
				return err
			}
			record = rp
			return nil
		})
		if err != nil {
			fail(w, 400, err)
			return
		}
		if record != nil {
			created++
			items = append(items, s.repairRecordView(*record))
			if record.State == "waiting" && s.notifier != nil {
				s.notifier.NotifyAlert("asset_warning", "文件异常待补档", filepath.Base(a.FinalPath)+"："+record.Reason, time.Hour)
			}
		}
	}
	respond(w, M{"created": created, "local_restored": localRestored, "excluded_skipped": excludedSkipped, "items": items}, nil)
}

// ---------- #49 系统健康监控 ----------

// wave2dLoadHealthThresholds 读取已保存阈值，缺省时由采集器归一化为 90% / 1024MB。
func (s *Server) wave2dLoadHealthThresholds() sysmetrics.Thresholds {
	var th sysmetrics.Thresholds
	_ = s.db.AppSettingJSON(healthThresholdsKey, &th)
	return th
}

// wave2dCollector 惰性创建健康采集器并随 s.ctx 结束采样。
func (s *Server) wave2dCollector() *sysmetrics.Collector {
	if v, ok := s.extState.Load(wave2dHealthKey); ok {
		return v.(*sysmetrics.Collector)
	}
	c := sysmetrics.NewCollector(sysmetrics.Options{Thresholds: s.wave2dLoadHealthThresholds()})
	c.Sample()
	v, loaded := s.extState.LoadOrStore(wave2dHealthKey, c)
	if !loaded && s.ctx.Err() == nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			c.Run(s.ctx)
		}()
	}
	return v.(*sysmetrics.Collector)
}

func (s *Server) getHealthMetrics(w http.ResponseWriter, r *http.Request) {
	snap := s.wave2dCollector().Snapshot()
	respond(w, M{
		"scope":      snap.Scope,
		"current":    snap.Processes["main"],
		"processes":  snap.Processes,
		"series":     snap.Series,
		"alerts":     snap.Alerts,
		"thresholds": snap.Thresholds,
	}, nil)
}

func (s *Server) putHealthThresholds(w http.ResponseWriter, r *http.Request) {
	var req sysmetrics.Thresholds
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.CPUPercent <= 0 || req.CPUPercent > 10000 || math.IsNaN(req.CPUPercent) || math.IsInf(req.CPUPercent, 0) {
		fail(w, 400, errors.New("CPU 阈值必须在 0..10000% 之间"))
		return
	}
	if req.RSSMB <= 0 || req.RSSMB > 1<<20 {
		fail(w, 400, errors.New("内存阈值必须在 1..1048576 MB 之间"))
		return
	}
	if err := s.saveProxySetting(r.Context(), healthThresholdsKey, req); err != nil {
		fail(w, 400, err)
		return
	}
	s.wave2dCollector().SetThresholds(req)
	respond(w, M{"ok": true}, nil)
}

// ---------- #50 异常自愈 ----------

// wave2dRecoveryScopes 定义可自愈的故障域及对应的任务暂停原因。
var wave2dRecoveryScopes = []struct {
	Scope   string
	Reasons []string
}{
	{"network", []string{"network_error"}},
	{"storage", []string{"storage_unavailable", "disk_low"}},
	{"proxy", []string{"network_error"}},
	{"telegram", []string{"network_error"}},
}

// wave2dScopeHealthy 探测单个故障域当前是否恢复，返回结论与说明。
func (s *Server) wave2dScopeHealthy(scope string) (bool, string) {
	switch scope {
	case "network":
		s.mu.RLock()
		ss, sessErr := s.sessions, s.sessionError
		s.mu.RUnlock()
		if ss == nil {
			return false, "会话未建立，网络或登录不可用"
		}
		if sessErr != "" {
			return false, "会话异常：" + sessErr
		}
		return true, "网络连接正常"
	case "storage":
		for _, v := range s.volumes() {
			if v.Warning {
				return false, "存在低空间或不可用目录：" + v.Path
			}
		}
		return true, "存储空间正常"
	case "proxy":
		if !s.proxyReady() {
			return false, "内置代理尚未就绪"
		}
		return true, "代理通道正常"
	case "telegram":
		s.mu.RLock()
		ss := s.sessions
		s.mu.RUnlock()
		if ss == nil {
			return false, "Telegram 会话未登录"
		}
		if until := ss.BackoffUntil(); until.After(time.Now()) {
			return false, "Telegram 限流冷却至 " + until.Format(time.RFC3339)
		}
		return true, "Telegram 会话正常"
	}
	return false, "未知故障域"
}

// wave2dRecoveryBackoff 按尝试次数计算 30s..15m 指数退避并附加随机抖动。
func wave2dRecoveryBackoff(attempt int64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := 30 * time.Second
	for i := int64(1); i < attempt && base < 15*time.Minute; i++ {
		base *= 2
	}
	if base > 15*time.Minute {
		base = 15 * time.Minute
	}
	jitter := time.Duration(rand.Int63n(int64(base / 4)))
	return base + jitter
}

// wave2dResumeAllowed 校验手动暂停、分时调度、每日额度与 Telegram 冷却门禁。
func (s *Server) wave2dResumeAllowed(now time.Time) (bool, string) {
	if s.paused.Load() {
		return false, "队列已手动暂停"
	}
	sched, err := s.db.EffectiveSchedule(now, false)
	if err == nil && sched.Mode == "paused" {
		return false, "当前处于分时调度暂停时段"
	}
	if accountID := s.extAccountID(); accountID > 0 {
		if quota, err := s.db.QuotaUsage(now, accountID); err == nil && quota.Enabled {
			if quota.RemainingFiles != nil && *quota.RemainingFiles <= 0 {
				return false, "当日文件额度已用尽"
			}
			if quota.RemainingBytes != nil && *quota.RemainingBytes <= 0 {
				return false, "当日流量额度已用尽"
			}
		}
	}
	s.mu.RLock()
	ss := s.sessions
	s.mu.RUnlock()
	if ss != nil && ss.BackoffUntil().After(now) {
		return false, "Telegram 限流冷却中"
	}
	return true, ""
}

// wave2dRunRecoveryCheck 逐个故障域执行探测与退避，连续两次 OK 才恢复受阻任务。
func (s *Server) wave2dRunRecoveryCheck(ctx context.Context, force bool) int {
	now := time.Now()
	resumed := 0
	blocked, _ := s.db.CountBlockedRecoveryTasks()
	for _, def := range wave2dRecoveryScopes {
		if ctx.Err() != nil {
			break
		}
		state, err := s.db.GetRecoveryState(def.Scope, "")
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if !exists {
			state = store.RecoveryState{Scope: def.Scope, Reason: def.Reasons[0], Revision: 1}
		}
		if !force && state.NextAt > now.Unix() {
			continue
		}
		ok, detail := s.wave2dScopeHealthy(def.Scope)
		if ok {
			if !exists {
				// 无历史故障记录时仅在存在受阻任务时开始计数，避免空转写库。
				if blocked == 0 {
					continue
				}
				state.ConsecutiveOK = 1
				state.LastOK = now.Unix()
				state.Detail = detail
				_ = s.db.SaveRecoveryState(ctx, state)
				continue
			}
			state.ConsecutiveOK++
			state.LastOK = now.Unix()
			state.NextAt = 0
			state.Detail = detail
			if state.ConsecutiveOK >= 2 {
				if allowed, gate := s.wave2dResumeAllowed(now); allowed {
					for _, reason := range def.Reasons {
						n, err := s.db.ResumeRecoveryTasks(ctx, reason, s.extAccountID())
						if err == nil {
							resumed += n
						}
					}
					state.Attempt = 0
					state.ConsecutiveOK = 0
					state.Detail = detail + "，已恢复受阻任务"
				} else {
					state.Detail = detail + "，等待门禁放行：" + gate
				}
			}
			_ = s.db.SaveRecoveryState(ctx, state)
			continue
		}
		state.ConsecutiveOK = 0
		state.Attempt++
		state.NextAt = now.Add(wave2dRecoveryBackoff(state.Attempt)).Unix()
		state.Detail = detail
		_ = s.db.SaveRecoveryState(ctx, state)
	}
	return resumed
}

func (s *Server) recoveryStateViews() ([]M, *int64) {
	states, err := s.db.ListRecoveryStates()
	if err != nil {
		return []M{}, nil
	}
	var nextCheck *int64
	views := make([]M, 0, len(states))
	for _, st := range states {
		v := M{
			"scope": st.Scope, "resource_id": st.ResourceID, "reason": st.Reason,
			"attempt": st.Attempt, "revision": st.Revision, "consecutive_ok": st.ConsecutiveOK,
			"detail": st.Detail,
		}
		if st.NextAt > 0 {
			v["next_at"] = st.NextAt
			if nextCheck == nil || st.NextAt < *nextCheck {
				ts := st.NextAt
				nextCheck = &ts
			}
		} else {
			v["next_at"] = nil
		}
		if st.LastOK > 0 {
			v["last_ok"] = st.LastOK
		} else {
			v["last_ok"] = nil
		}
		views = append(views, v)
	}
	return views, nextCheck
}

func (s *Server) getRecoveryStatus(w http.ResponseWriter, r *http.Request) {
	views, nextCheck := s.recoveryStateViews()
	blocked, err := s.db.CountBlockedRecoveryTasks()
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{
		"states": views, "blocked_tasks": blocked,
		"manual_paused": s.paused.Load(), "next_check_at": nextCheck,
	}, nil)
}

func (s *Server) checkRecoveryNow(w http.ResponseWriter, r *http.Request) {
	resumed := s.wave2dRunRecoveryCheck(r.Context(), true)
	views, _ := s.recoveryStateViews()
	message := "已执行恢复检查，暂无可恢复任务"
	if resumed > 0 {
		message = fmt.Sprintf("已恢复 %d 个受阻任务", resumed)
	}
	respond(w, M{"states": views, "resumed_tasks": resumed, "message": message}, nil)
}

// wave2dRecoveryLoop 周期执行自愈检查，尊重每个故障域的退避时间。
func (s *Server) wave2dRecoveryLoop() {
	defer s.wg.Done()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		s.wave2dRunRecoveryCheck(s.ctx, false)
	}
}
