package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

type proxySubscriptionView struct {
	proxy.SubscriptionSummary
	NodeCount int `json:"node_count"`
}

func subscriptionViews(cat proxy.Catalog) []proxySubscriptionView {
	counts := make(map[string]int, len(cat.Subscriptions))
	for _, n := range cat.Nodes {
		if n.SubscriptionID != "" && !n.RemovedFromSub {
			counts[n.SubscriptionID]++
		}
	}
	items := make([]proxySubscriptionView, 0, len(cat.Subscriptions))
	for _, sub := range cat.Subscriptions {
		items = append(items, proxySubscriptionView{
			SubscriptionSummary: sub.Summary(),
			NodeCount:           counts[sub.ID],
		})
	}
	return items
}

func subscriptionView(sub proxy.Subscription, nodes []proxy.Node) proxySubscriptionView {
	count := 0
	for _, n := range nodes {
		if n.SubscriptionID == sub.ID && !n.RemovedFromSub {
			count++
		}
	}
	return proxySubscriptionView{
		SubscriptionSummary: sub.Summary(),
		NodeCount:           count,
	}
}

func (s *Server) listProxySubscriptions(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	prof := s.proxyProf
	cat := s.proxyCat
	s.mu.RUnlock()

	items := subscriptionViews(cat)
	respond(w, M{
		"items":    items,
		"total":    len(items),
		"revision": prof.Revision,
	}, nil)
}

type createSubscriptionRequest struct {
	Name               string `json:"name"`
	URL                string `json:"url"`
	FetchChannel       string `json:"fetch_channel"` // auto | direct | proxy
	UpdateIntervalHour int    `json:"update_interval_hour"`
	FetchNow           bool   `json:"fetch_now"`
}

// resolveFetchChannel 将请求里的拉取通道（auto/direct/proxy）归一化为持久化 fetch_mode。
func normalizeFetchChannel(raw string) (channel string, storedMode string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "auto", proxy.FetchModeDirect, true
	case "direct":
		return "direct", proxy.FetchModeDirect, true
	case "proxy", "current_proxy":
		return "proxy", proxy.FetchModeCurrentProxy, true
	default:
		return "", "", false
	}
}

func (s *Server) fetchSubscriptionContent(ctx context.Context, rawURL, channel string) (proxy.SubscriptionFetchResult, error) {
	fetcher := s.subFetcher
	if fetcher == nil {
		fetcher = proxy.NewSubscriptionFetcher(proxy.DefaultSubscriptionFetchConfig())
	}
	switch channel {
	case "direct":
		return fetcher.FetchWithMeta(ctx, rawURL, "")
	case "proxy":
		if s.proxyMgr == nil {
			return proxy.SubscriptionFetchResult{}, proxy.ErrProxyUnavailable
		}
		lease, err := s.proxyMgr.Acquire(ctx)
		if err != nil {
			return proxy.SubscriptionFetchResult{}, err
		}
		defer lease.Release()
		if lease.URL == "" {
			// 明确指定经代理拉取，但当前模式为直连时返回不可用，避免误导用户。
			return proxy.SubscriptionFetchResult{}, proxy.ErrProxyUnavailable
		}
		return fetcher.FetchWithMeta(ctx, rawURL, lease.URL)
	default: // auto：若当前代理可用则优先经代理，冷启动或代理未就绪时回退直连
		if s.proxyMgr != nil && s.proxyReady() {
			if lease, err := s.proxyMgr.Acquire(ctx); err == nil {
				proxyURL := lease.URL
				res, fetchErr := fetcher.FetchWithMeta(ctx, rawURL, proxyURL)
				lease.Release()
				if fetchErr == nil {
					return res, nil
				}
				if proxyURL == "" {
					return proxy.SubscriptionFetchResult{}, fetchErr
				}
			}
		}
		return fetcher.FetchWithMeta(ctx, rawURL, "")
	}
}

func (s *Server) createProxySubscription(w http.ResponseWriter, r *http.Request) {
	var req createSubscriptionRequest
	if err := decode(r, &req); err != nil {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, err.Error())
		return
	}
	channel, fetchMode, ok := normalizeFetchChannel(req.FetchChannel)
	if !ok {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, "不支持的拉取通道，仅支持 auto、direct 或 proxy")
		return
	}
	id, err := proxy.GenerateID("sub")
	if err != nil {
		failCode(w, http.StatusInternalServerError, "", "生成订阅标识失败")
		return
	}
	name := strings.TrimSpace(req.Name)
	sub := proxy.Subscription{
		ID:                 id,
		Name:               name,
		URL:                strings.TrimSpace(req.URL),
		Enabled:            true,
		FetchMode:          fetchMode,
		UpdateIntervalHour: req.UpdateIntervalHour,
	}
	if err := proxy.ValidateSubscription(sub, nil); err != nil {
		failProxyError(w, err)
		return
	}
	if sub.Name == "" {
		sub.Name = sub.Summary().Host
	}

	s.proxyOpMu.Lock()
	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()
	if len(curCat.Subscriptions) >= proxy.MaxSubscriptions {
		s.proxyOpMu.Unlock()
		failCode(w, http.StatusBadRequest, proxy.CodeTooManySubs, "订阅总数超出限制")
		return
	}

	nextCat := curCat
	nextCat.Subscriptions = append(append([]proxy.Subscription(nil), curCat.Subscriptions...), sub)
	nextProf := curProf
	nextProf.Revision++
	if err := proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, nextProf, nextCat); err != nil {
		s.proxyOpMu.Unlock()
		failProxyError(w, err)
		return
	}
	s.mu.Lock()
	s.proxyProf = nextProf
	s.proxyCat = nextCat
	s.mu.Unlock()
	if s.proxyMgr != nil {
		s.proxyMgr.UpdateCatalog(nextCat)
	}
	s.proxyOpMu.Unlock()

	resp := M{
		"subscription":        subscriptionView(sub, nextCat.Nodes),
		"fetched":             false,
		"imported":            0,
		"rejected":            0,
		"issues":              []proxy.ImportIssue{},
		"active_node_removed": false,
		"revision":            nextProf.Revision,
	}
	if req.FetchNow {
		updatedSub, mergedRes, fetchErr := s.doRefreshSubscription(r.Context(), sub.ID, channel)
		if fetchErr != nil {
			code := proxy.ErrorCode(fetchErr)
			resp["subscription"] = subscriptionView(updatedSub, nextCat.Nodes)
			resp["fetch_error_code"] = code
			resp["fetch_error_message"] = redact.RedactString(fetchErr.Error())
		} else {
			s.mu.RLock()
			latestNodes := s.proxyCat.Nodes
			latestRev := s.proxyProf.Revision
			s.mu.RUnlock()
			resp["subscription"] = subscriptionView(updatedSub, latestNodes)
			resp["fetched"] = true
			resp["imported"] = mergedRes.imported
			resp["rejected"] = mergedRes.rejected
			resp["issues"] = mergedRes.issues
			resp["active_node_removed"] = mergedRes.activeRemoved
			resp["revision"] = latestRev
		}
	}
	respond(w, resp, nil)
}

type refreshSubscriptionRequest struct {
	FetchChannel string `json:"fetch_channel"`
}

type subRefreshOutcome struct {
	imported      int
	rejected      int
	issues        []proxy.ImportIssue
	activeRemoved bool
}

func (s *Server) doRefreshSubscription(ctx context.Context, subID, channel string) (proxy.Subscription, subRefreshOutcome, error) {
	s.mu.RLock()
	var sub proxy.Subscription
	found := false
	for _, item := range s.proxyCat.Subscriptions {
		if item.ID == subID {
			sub = item
			found = true
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return proxy.Subscription{}, subRefreshOutcome{}, proxy.ErrNodeNotFound
	}
	if channel == "" {
		if sub.FetchMode == proxy.FetchModeCurrentProxy {
			channel = "proxy"
		} else {
			channel = "direct"
		}
	}

	now := time.Now().Unix()
	fetchRes, fetchErr := s.fetchSubscriptionContent(ctx, sub.URL, channel)
	var parsed proxy.ImportResult
	if fetchErr == nil {
		parsed, fetchErr = proxy.ParseSubscription(fetchRes.Body, proxy.ParseSubscriptionOptions{
			SubscriptionID: sub.ID,
			BlockedPorts:   []uint16{uint16(s.cfg.ServicePort)},
		})
	}

	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()

	subIdx := -1
	for i, item := range curCat.Subscriptions {
		if item.ID == subID {
			subIdx = i
			break
		}
	}
	if subIdx < 0 {
		return proxy.Subscription{}, subRefreshOutcome{}, proxy.ErrNodeNotFound
	}

	nextCat := curCat
	nextCat.Subscriptions = append([]proxy.Subscription(nil), curCat.Subscriptions...)
	updatedSub := nextCat.Subscriptions[subIdx]
	updatedSub.LastAttemptAt = now

	if fetchErr != nil {
		errCode := proxy.ErrorCode(fetchErr)
		if errCode == "" {
			errCode = proxy.CodeSubFetchFailed
		}
		updatedSub.LastErrorCode = errCode
		nextCat.Subscriptions[subIdx] = updatedSub
		nextProf := curProf
		nextProf.Revision++
		_ = proxy.SaveState(ctx, s.db, s.cfg.SecretKey, nextProf, nextCat)
		s.mu.Lock()
		s.proxyProf = nextProf
		s.proxyCat = nextCat
		s.mu.Unlock()
		if s.proxyMgr != nil {
			s.proxyMgr.UpdateCatalog(nextCat)
		}
		return updatedSub, subRefreshOutcome{}, fetchErr
	}

	merged, activeRemoved := proxy.MergeSubscriptionNodes(curCat.Nodes, subID, parsed.Nodes, curProf.ActiveNodeID)
	nextCat.Nodes = merged
	updatedSub.LastSuccessAt = now
	updatedSub.LastErrorCode = ""
	updatedSub.UserInfo = fetchRes.UserInfo
	nextCat.Subscriptions[subIdx] = updatedSub

	nextProf := curProf
	nextProf.Revision++
	if err := proxy.SaveState(ctx, s.db, s.cfg.SecretKey, nextProf, nextCat); err != nil {
		return updatedSub, subRefreshOutcome{}, err
	}
	s.mu.Lock()
	s.proxyProf = nextProf
	s.proxyCat = nextCat
	s.mu.Unlock()
	if s.proxyMgr != nil {
		s.proxyMgr.UpdateCatalog(nextCat)
	}

	issues := make([]proxy.ImportIssue, 0, len(parsed.Rejected)+len(parsed.Warnings))
	issues = append(issues, parsed.Rejected...)
	issues = append(issues, parsed.Warnings...)
	return updatedSub, subRefreshOutcome{
		imported:      len(parsed.Nodes),
		rejected:      len(parsed.Rejected),
		issues:        issues,
		activeRemoved: activeRemoved,
	}, nil
}

func (s *Server) refreshProxySubscription(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req refreshSubscriptionRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, err.Error())
			return
		}
	}
	channel := ""
	if req.FetchChannel != "" {
		c, _, ok := normalizeFetchChannel(req.FetchChannel)
		if !ok {
			failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, "不支持的拉取通道，仅支持 auto、direct 或 proxy")
			return
		}
		channel = c
	}

	sub, outcome, err := s.doRefreshSubscription(r.Context(), id, channel)
	if err != nil {
		failProxyError(w, err)
		return
	}
	s.mu.RLock()
	latestNodes := s.proxyCat.Nodes
	latestRev := s.proxyProf.Revision
	s.mu.RUnlock()

	respond(w, M{
		"subscription":        subscriptionView(sub, latestNodes),
		"imported":            outcome.imported,
		"rejected":            outcome.rejected,
		"issues":              outcome.issues,
		"active_node_removed": outcome.activeRemoved,
		"revision":            latestRev,
	}, nil)
}

func (s *Server) deleteProxySubscription(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()

	subIdx := -1
	for i, sub := range curCat.Subscriptions {
		if sub.ID == id {
			subIdx = i
			break
		}
	}
	if subIdx < 0 {
		failProxyError(w, proxy.ErrNodeNotFound)
		return
	}

	activeInSub := false
	for _, n := range curCat.Nodes {
		if n.SubscriptionID == id && n.ID == curProf.ActiveNodeID {
			activeInSub = true
			break
		}
	}
	if activeInSub && curProf.Mode == proxy.ModeBuiltin {
		failCode(w, http.StatusConflict, codeActiveNodeInUse, "该订阅包含当前正在使用的节点，请先切换节点或代理模式后再删除")
		return
	}

	nextCat := curCat
	nextCat.Subscriptions = make([]proxy.Subscription, 0, len(curCat.Subscriptions)-1)
	nextCat.Subscriptions = append(nextCat.Subscriptions, curCat.Subscriptions[:subIdx]...)
	nextCat.Subscriptions = append(nextCat.Subscriptions, curCat.Subscriptions[subIdx+1:]...)

	keptNodes := make([]proxy.Node, 0, len(curCat.Nodes))
	removedNodes := 0
	for _, n := range curCat.Nodes {
		if n.SubscriptionID == id {
			removedNodes++
			continue
		}
		keptNodes = append(keptNodes, n)
	}
	nextCat.Nodes = keptNodes

	nextProf := curProf
	if activeInSub {
		nextProf.ActiveNodeID = ""
	}
	nextProf.Revision++

	if err := proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, nextProf, nextCat); err != nil {
		failProxyError(w, err)
		return
	}
	s.mu.Lock()
	s.proxyProf = nextProf
	s.proxyCat = nextCat
	s.mu.Unlock()
	if s.proxyMgr != nil {
		if activeInSub && nextProf.Mode != proxy.ModeBuiltin {
			_ = s.proxyMgr.Apply(r.Context(), nextProf, nextCat, nil)
		} else {
			s.proxyMgr.UpdateCatalog(nextCat)
		}
	}
	respond(w, M{
		"ok":            true,
		"deleted_id":    id,
		"removed_nodes": removedNodes,
		"revision":      nextProf.Revision,
	}, nil)
}
