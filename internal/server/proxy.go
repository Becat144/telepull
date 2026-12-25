package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

const (
	codeRevisionConflict = "REVISION_CONFLICT"
	codeActiveNodeInUse  = "ACTIVE_NODE_IN_USE"
)

func (s *Server) registerProxy(m *http.ServeMux) {
	m.HandleFunc("GET /api/proxy/status", s.getProxyStatus)
	m.HandleFunc("PUT /api/proxy/mode", s.putProxyMode)
	m.HandleFunc("POST /api/proxy/retry", s.retryProxy)
	m.HandleFunc("POST /api/proxy/speedtest", s.speedProxy)
	m.HandleFunc("POST /api/proxy/site-test", s.siteTestProxy)
	m.HandleFunc("GET /api/proxy/ip-info", s.ipInfoProxy)

	m.HandleFunc("GET /api/proxy/nodes", s.listProxyNodes)
	m.HandleFunc("POST /api/proxy/nodes/import", s.importProxyNodes)
	m.HandleFunc("POST /api/proxy/nodes/{id}/select", s.selectProxyNode)
	m.HandleFunc("POST /api/proxy/nodes/{id}/test", s.testProxyNode)
	m.HandleFunc("DELETE /api/proxy/nodes/{id}", s.deleteProxyNode)

	m.HandleFunc("GET /api/proxy/subscriptions", s.listProxySubscriptions)
	m.HandleFunc("POST /api/proxy/subscriptions", s.createProxySubscription)
	m.HandleFunc("POST /api/proxy/subscriptions/{id}/refresh", s.refreshProxySubscription)
	m.HandleFunc("DELETE /api/proxy/subscriptions/{id}", s.deleteProxySubscription)
}

func decodeLimit(r *http.Request, v any, limit int64) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return errors.New("请求正文无效，请检查字段和类型")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("仅允许一个 JSON 对象")
	}
	return nil
}

func proxyHTTPStatus(code string) int {
	switch code {
	case proxy.CodeNodeNotFound:
		return http.StatusNotFound
	case proxy.CodeSwitchBusy, codeRevisionConflict, codeActiveNodeInUse:
		return http.StatusConflict
	case proxy.CodeInputTooLarge, proxy.CodeSubTooLarge:
		return http.StatusRequestEntityTooLarge
	case proxy.CodeSubFetchFailed, proxy.CodeSubRedirectBlocked, proxy.CodeSubDecodeFailed:
		return http.StatusBadGateway
	case proxy.CodeCoreMissing, proxy.CodeCoreInvalid, proxy.CodeCoreVersion, proxy.CodeProxyUnavailable:
		return http.StatusServiceUnavailable
	case proxy.CodeCoreNotReady:
		return http.StatusGatewayTimeout
	case proxy.CodeConfigCorrupted, proxy.CodeDecryptFailed:
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}

func failProxyError(w http.ResponseWriter, err error) {
	code := proxy.ErrorCode(err)
	if code == "" && errors.Is(err, proxy.ErrProxyUnavailable) {
		code = proxy.CodeProxyUnavailable
	}
	msg := err.Error()
	var pe *proxy.Error
	if errors.As(err, &pe) && pe.Message != "" {
		msg = pe.Message
	}
	failCode(w, proxyHTTPStatus(code), code, redact.RedactString(msg))
}

type proxyStatusResponse struct {
	Mode              proxy.Mode         `json:"mode"`
	Revision          uint64             `json:"revision"`
	Available         bool               `json:"available"`
	CoreName          string             `json:"core_name"`
	CoreVersion       string             `json:"core_version,omitempty"`
	State             proxy.State        `json:"state"`
	Generation        uint64             `json:"generation"`
	ActiveLeases      int64              `json:"active_leases"`
	RetiringInstances int                `json:"retiring_instances"`
	RestartCount      int                `json:"restart_count"`
	MemoryBytes       int64              `json:"memory_bytes,omitempty"`
	StartedAt         int64              `json:"started_at,omitempty"`
	NextRetryAt       int64              `json:"next_retry_at,omitempty"`
	ActiveNodeID      string             `json:"active_node_id,omitempty"`
	ActiveNode        *proxy.NodeSummary `json:"active_node,omitempty"`
	ExternalHost      string             `json:"external_host,omitempty"`
	ExternalURL       string             `json:"external_url,omitempty"`
	ExternalHasAuth   bool               `json:"external_has_auth,omitempty"`
	NodeCount         int                `json:"node_count"`
	SubscriptionCount int                `json:"subscription_count"`
	LastErrorCode     string             `json:"last_error_code,omitempty"`
	LastErrorMessage  string             `json:"last_error_message,omitempty"`
}

func (s *Server) buildProxyStatus() proxyStatusResponse {
	s.mu.RLock()
	prof := s.proxyProf
	cat := s.proxyCat
	mgr := s.proxyMgr
	s.mu.RUnlock()

	resp := proxyStatusResponse{
		Mode:              prof.Mode,
		Revision:          prof.Revision,
		Available:         true,
		CoreName:          proxy.DefaultCoreName,
		State:             proxy.StateDisabled,
		ActiveNodeID:      prof.ActiveNodeID,
		NodeCount:         len(cat.Nodes),
		SubscriptionCount: len(cat.Subscriptions),
	}
	if resp.Mode == "" {
		resp.Mode = proxy.ModeDirect
	}
	if mgr != nil {
		st := mgr.Status()
		resp.Mode = st.Mode
		resp.Revision = st.Revision
		resp.CoreName = st.CoreName
		resp.CoreVersion = st.CoreVersion
		resp.State = st.State
		resp.Generation = st.Generation
		resp.ActiveLeases = st.ActiveLeases
		resp.RetiringInstances = st.RetiringInstances
		resp.RestartCount = st.RestartCount
		resp.MemoryBytes = st.MemoryBytes
		resp.StartedAt = st.StartedAt
		resp.NextRetryAt = st.NextRetryAt
		resp.ActiveNodeID = st.ActiveNodeID
		resp.ExternalHost = st.ExternalHost
		resp.ExternalHasAuth = st.ExternalHasAuth
		resp.LastErrorCode = st.LastErrorCode
		resp.LastErrorMessage = redact.RedactString(st.LastErrorMessage)
		if st.Mode == proxy.ModeBuiltin {
			resp.Available = st.State == proxy.StateRunning || st.State == proxy.StateSwitching
		}
	}
	if resp.ActiveNodeID != "" {
		if n, ok := cat.FindNode(resp.ActiveNodeID); ok {
			sum := n.Summary()
			resp.ActiveNode = &sum
		}
	}
	if resp.Mode == proxy.ModeExternal && prof.ExternalURL != "" {
		if u, err := url.Parse(prof.ExternalURL); err == nil {
			resp.ExternalHasAuth = u.User != nil
			resp.ExternalHost = u.Host
			u.User = nil
			resp.ExternalURL = u.String()
		}
	}
	return resp
}

func (s *Server) proxyReady() bool {
	if s.proxyMgr == nil {
		return true
	}
	st := s.proxyMgr.Status()
	if st.Mode != proxy.ModeBuiltin {
		return true
	}
	return st.State == proxy.StateRunning || st.State == proxy.StateSwitching
}

func (s *Server) triggerBindAsync() {
	s.mu.Lock()
	if s.sessions != nil || s.flow != nil {
		s.mu.Unlock()
		return
	}
	if s.api.Mode() == "tdl" {
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.bindAsync()
		}()
		return
	}
	_ = s.bind()
	s.mu.Unlock()
}

func (s *Server) getProxyStatus(w http.ResponseWriter, r *http.Request) {
	respond(w, s.buildProxyStatus(), nil)
}

type proxyModeRequest struct {
	Mode         proxy.Mode `json:"mode"`
	ProxyURL     *string    `json:"proxy_url"`
	KeepAuth     bool       `json:"keep_auth"`
	ActiveNodeID string     `json:"active_node_id"`
	Revision     *uint64    `json:"revision"`
}

func (s *Server) putProxyMode(w http.ResponseWriter, r *http.Request) {
	var req proxyModeRequest
	if err := decode(r, &req); err != nil {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, err.Error())
		return
	}
	if !req.Mode.Valid() {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidMode, "不支持的代理模式，仅支持 direct、external 或 builtin")
		return
	}

	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()

	if req.Revision != nil && *req.Revision != curProf.Revision {
		failCode(w, http.StatusConflict, codeRevisionConflict, "代理配置已被其他操作更新，请刷新后重试")
		return
	}

	next := curProf
	switch req.Mode {
	case proxy.ModeDirect:
		if (req.ProxyURL != nil && *req.ProxyURL != "") || req.ActiveNodeID != "" {
			failCode(w, http.StatusBadRequest, proxy.CodeConflictingParam, "直连模式不能同时指定 proxy_url 或 active_node_id")
			return
		}
		next.Mode = proxy.ModeDirect
		next.ExternalURL = ""
		next.Revision++
	case proxy.ModeExternal:
		if req.ActiveNodeID != "" {
			failCode(w, http.StatusBadRequest, proxy.CodeConflictingParam, "外部代理模式不能同时指定 active_node_id")
			return
		}
		rawURL := curProf.ExternalURL
		if req.ProxyURL != nil {
			updated, err := proxy.ApplyLegacyProxyUpdate(curProf, *req.ProxyURL, req.KeepAuth)
			if err != nil {
				failProxyError(w, err)
				return
			}
			if updated.Mode != proxy.ModeExternal {
				failCode(w, http.StatusBadRequest, proxy.CodeMissingParam, "外部代理模式必须提供代理地址")
				return
			}
			rawURL = updated.ExternalURL
		}
		if rawURL == "" {
			failCode(w, http.StatusBadRequest, proxy.CodeMissingParam, "外部代理模式必须提供代理地址")
			return
		}
		next.Mode = proxy.ModeExternal
		next.ExternalURL = rawURL
		next.Revision++
	case proxy.ModeBuiltin:
		if req.ProxyURL != nil && *req.ProxyURL != "" {
			failCode(w, http.StatusBadRequest, proxy.CodeConflictingParam, "内置代理模式不能同时指定 proxy_url")
			return
		}
		nodeID := req.ActiveNodeID
		if nodeID == "" {
			nodeID = curProf.ActiveNodeID
		}
		if nodeID == "" {
			failCode(w, http.StatusBadRequest, proxy.CodeMissingParam, "内置代理模式必须选择活动节点")
			return
		}
		if _, ok := curCat.FindNode(nodeID); !ok {
			failProxyError(w, proxy.ErrNodeNotFound)
			return
		}
		next.Mode = proxy.ModeBuiltin
		next.ActiveNodeID = nodeID
		next.Revision++
	}

	s.mu.Lock()
	if s.bindCancel != nil {
		s.bindCancel()
	}
	s.mu.Unlock()

	persist := func(p proxy.Profile, c proxy.Catalog) error {
		return proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, p, c)
	}
	if s.proxyMgr != nil {
		if err := s.proxyMgr.Apply(r.Context(), next, curCat, persist); err != nil {
			failProxyError(w, err)
			return
		}
	} else if err := persist(next, curCat); err != nil {
		failProxyError(w, err)
		return
	}

	s.mu.Lock()
	s.proxyProf = next
	if next.Mode == proxy.ModeExternal {
		_ = s.setProxy(next.ExternalURL)
	} else {
		_ = s.setProxy("")
	}
	s.mu.Unlock()

	if s.proxyReady() {
		s.triggerBindAsync()
	}
	respond(w, s.buildProxyStatus(), nil)
}

func (s *Server) retryProxy(w http.ResponseWriter, r *http.Request) {
	if s.proxyMgr == nil {
		failCode(w, http.StatusServiceUnavailable, proxy.CodeProxyUnavailable, "代理管理器未初始化")
		return
	}
	if err := s.proxyMgr.Retry(r.Context()); err != nil {
		failProxyError(w, err)
		return
	}
	if s.proxyReady() {
		s.triggerBindAsync()
	}
	respond(w, s.buildProxyStatus(), nil)
}
