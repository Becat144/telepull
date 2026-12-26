package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const (
	quickTokenHashKey = "quick_download_token_hash"
	quickTokenHintKey = "quick_download_token_hint"
)

var (
	linkSplitRe    = regexp.MustCompile(`[\s,，;；]+`)
	validUsername  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)
	reservedTGPath = map[string]bool{"c": true, "s": true, "joinchat": true, "addstickers": true, "addlist": true, "proxy": true, "socks": true, "share": true, "iv": true, "login": true}
)

type ParsedLink struct {
	Raw       string `json:"raw"`
	Username  string `json:"username,omitempty"`
	ChannelID int64  `json:"channel_id,omitempty"`
	MsgID     int64  `json:"msg_id"`
}

func ParseTelegramLinks(raw string) ([]ParsedLink, error) {
	parts := linkSplitRe.Split(strings.TrimSpace(raw), -1)
	var out []ParsedLink
	seen := make(map[string]bool)
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		item, err := parseOneTelegramLink(p)
		if err != nil {
			return nil, fmt.Errorf("链接 %q 无效: %w", p, err)
		}
		key := fmt.Sprintf("%s:%d:%d", strings.ToLower(item.Username), item.ChannelID, item.MsgID)
		if !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
		if len(out) > 50 {
			return nil, errors.New("单次最多解析 50 条链接")
		}
	}
	if len(out) == 0 {
		return nil, errors.New("请粘贴至少一条 Telegram 消息链接")
	}
	return out, nil
}

func parseOneTelegramLink(raw string) (ParsedLink, error) {
	target := raw
	if !strings.Contains(target, "://") && (strings.HasPrefix(strings.ToLower(target), "t.me/") || strings.HasPrefix(strings.ToLower(target), "telegram.me/")) {
		target = "https://" + target
	}
	u, err := url.Parse(target)
	if err != nil {
		return ParsedLink{}, errors.New("URL 格式错误")
	}
	if strings.EqualFold(u.Scheme, "tg") {
		if !strings.EqualFold(u.Host, "privatepost") && !strings.EqualFold(u.Host, "resolve") {
			return ParsedLink{}, errors.New("不支持的 tg:// 链接类型")
		}
		q := u.Query()
		postStr := firstStr(q.Get("post"), q.Get("id"))
		msgID, err := strconv.ParseInt(postStr, 10, 64)
		if err != nil || msgID < 1 {
			return ParsedLink{}, errors.New("缺少有效的消息 ID")
		}
		if chStr := q.Get("channel"); chStr != "" {
			chID, err := strconv.ParseInt(chStr, 10, 64)
			if err != nil || chID < 1 {
				return ParsedLink{}, errors.New("频道 ID 无效")
			}
			return ParsedLink{Raw: raw, ChannelID: chID, MsgID: msgID}, nil
		}
		domain := strings.TrimPrefix(q.Get("domain"), "@")
		if !validUsername.MatchString(domain) {
			return ParsedLink{}, errors.New("频道用户名无效")
		}
		return ParsedLink{Raw: raw, Username: domain, MsgID: msgID}, nil
	}
	host := strings.ToLower(u.Hostname())
	if host != "t.me" && host != "www.t.me" && host != "telegram.me" && host != "www.telegram.me" {
		return ParsedLink{}, errors.New("仅支持 t.me 或 telegram.me 消息链接")
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) >= 3 && strings.EqualFold(segs[0], "s") {
		segs = segs[1:]
	}
	if len(segs) < 2 {
		return ParsedLink{}, errors.New("链接缺少频道标识或消息编号")
	}
	if strings.EqualFold(segs[0], "c") {
		if len(segs) < 3 {
			return ParsedLink{}, errors.New("私有频道链接格式应为 t.me/c/<频道ID>/<消息ID>")
		}
		chID, err := strconv.ParseInt(segs[1], 10, 64)
		if err != nil || chID < 1 {
			return ParsedLink{}, errors.New("私有频道数字 ID 无效")
		}
		msgID, err := strconv.ParseInt(segs[len(segs)-1], 10, 64)
		if err != nil || msgID < 1 {
			return ParsedLink{}, errors.New("消息数字 ID 无效")
		}
		return ParsedLink{Raw: raw, ChannelID: chID, MsgID: msgID}, nil
	}
	username := strings.TrimPrefix(segs[0], "@")
	if reservedTGPath[strings.ToLower(username)] || strings.HasPrefix(username, "+") || !validUsername.MatchString(username) {
		return ParsedLink{}, errors.New("公开频道用户名格式无效")
	}
	msgID, err := strconv.ParseInt(segs[len(segs)-1], 10, 64)
	if err != nil || msgID < 1 {
		return ParsedLink{}, errors.New("消息数字 ID 无效")
	}
	return ParsedLink{Raw: raw, Username: username, MsgID: msgID}, nil
}

func firstStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type quickLinkRequest struct {
	Links        string `json:"links"`
	IncludeGroup *bool  `json:"include_group"`
	TargetDir    string `json:"target_dir"`
	MediaMode    string `json:"media_mode"`
	Category     string `json:"category"`
	Priority     int64  `json:"priority"`
	AllowPartial bool   `json:"allow_partial"`
}

type quickLinkEntryResult struct {
	RawLink   string              `json:"raw_link"`
	Status    string              `json:"status"` // ready | duplicate | no_video | no_access | invalid
	ErrorCode string              `json:"error_code,omitempty"`
	Reason    string              `json:"reason,omitempty"`
	Items     []quickLinkItemView `json:"items,omitempty"`
}

type quickLinkItemView struct {
	Destination     taskDestination `json:"destination"`
	PeerKey         string          `json:"peer_key"`
	ChannelTitle    string          `json:"channel_title"`
	MsgID           int64           `json:"msg_id"`
	GroupedID       int64           `json:"grouped_id"`
	PartIndex       int             `json:"part_index"`
	PartTotal       int             `json:"part_total"`
	Title           string          `json:"title"`
	FileName        string          `json:"file_name"`
	FileSize        int64           `json:"file_size"`
	DurationSec     float64         `json:"duration_sec"`
	Width           int             `json:"width"`
	Height          int             `json:"height"`
	Tags            []string        `json:"tags"`
	MatchedCategory string          `json:"matched_category"`
	ResolvedTarget  string          `json:"resolved_target"`
	ResolvedMode    string          `json:"resolved_mode"`
	AlreadyExists   bool            `json:"already_exists"`
}

type resolvedQuickItem struct {
	dialog   store.Dialog
	result   ruleengine.RuleResult
	rawJSON  string
	decision ruleengine.RoutingDecision
}

func (s *Server) registerQuickDownload(m *http.ServeMux) {
	m.HandleFunc("POST /api/quick-download/parse", s.parseQuickDownload)
	m.HandleFunc("POST /api/quick-download", s.submitQuickDownload)
	m.HandleFunc("GET /api/quick-download/token", s.getQuickTokenStatus)
	m.HandleFunc("POST /api/quick-download/token", s.rotateQuickToken)
	m.HandleFunc("DELETE /api/quick-download/token", s.revokeQuickToken)
}

func (s *Server) resolveDialogForLink(ctx context.Context, ss *engine.Sessions, link ParsedLink, refreshed *bool) (store.Dialog, error) {
	findInCache := func() (store.Dialog, bool) {
		dialogs, err := s.db.Dialogs()
		if err != nil {
			return store.Dialog{}, false
		}
		for _, d := range dialogs {
			if link.ChannelID > 0 && d.RawPeerID == link.ChannelID && (d.PeerType == "channel" || d.PeerType == "chat") {
				return d, true
			}
			if link.Username != "" && strings.EqualFold(d.Username, link.Username) {
				return d, true
			}
		}
		return store.Dialog{}, false
	}
	if d, ok := findInCache(); ok {
		return d, nil
	}
	if !*refreshed {
		*refreshed = true
		_ = s.refreshDialogsAndProfile(ctx, ss)
		if d, ok := findInCache(); ok {
			return d, nil
		}
	}
	if link.ChannelID > 0 {
		return store.Dialog{
			PeerKey:    engine.FormatPeerKey("channel", link.ChannelID),
			PeerType:   "channel",
			RawPeerID:  link.ChannelID,
			TDLChatArg: strconv.FormatInt(link.ChannelID, 10),
			Title:      fmt.Sprintf("频道 %d", link.ChannelID),
		}, nil
	}
	// 公开频道可能绑定了多个用户名（主用户名/别名/收藏用户名），tdl chat ls 只返回其中一个；
	// 未命中本地对话缓存时交由 tdl chat export -c <username> 直接向 Telegram 解析。
	return store.Dialog{
		PeerType:   "channel",
		TDLChatArg: link.Username,
		Title:      "@" + link.Username,
	}, nil
}

func (s *Server) resolveQuickItemsDetailed(ctx context.Context, req quickLinkRequest) ([]resolvedQuickItem, []quickLinkItemView, []quickLinkEntryResult, error) {
	rawTokens := linkSplitRe.Split(strings.TrimSpace(req.Links), -1)
	var tokens []string
	for _, p := range rawTokens {
		p = strings.TrimSpace(p)
		if p != "" {
			tokens = append(tokens, p)
		}
	}
	if len(tokens) == 0 {
		return nil, nil, nil, errors.New("请粘贴至少一条 Telegram 消息链接")
	}
	if len(tokens) > 50 {
		return nil, nil, nil, errors.New("单次最多解析 50 条链接")
	}

	s.mu.RLock()
	ss := s.sessions
	defaultTarget := s.settings.DefaultTarget
	defaultMode := firstStr(s.settings.MediaMode, "flat")
	globalRouting := s.effectiveGlobalRouting()
	allowedRoots := slices.Clone(s.cfg.AllowedRoots)
	s.mu.RUnlock()

	if ss == nil {
		return nil, nil, nil, engine.ErrOffline
	}
	targetOverride := strings.TrimSpace(req.TargetDir)
	if targetOverride != "" {
		real, err := config.ValidateAllowedPath(targetOverride, allowedRoots)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := config.ProbeWritable(real, allowedRoots); err != nil {
			return nil, nil, nil, err
		}
		targetOverride = real
	}
	modeOverride := strings.TrimSpace(req.MediaMode)
	if modeOverride != "" && modeOverride != "tvshow" && modeOverride != "movie" && modeOverride != "flat" {
		return nil, nil, nil, errors.New("归档布局无效")
	}
	catOverride := strings.TrimSpace(req.Category)
	if catOverride != "" {
		if _, err := ruleengine.ChannelName(catOverride); err != nil || strings.ContainsAny(catOverride, "/\\") || strings.Contains(catOverride, "..") {
			return nil, nil, nil, errors.New("自定义分类目录名无效")
		}
	}
	includeGroup := req.IncludeGroup == nil || *req.IncludeGroup
	refreshed := false
	var resolved []resolvedQuickItem
	driveCfg, driveErr := s.driveService().Load()
	var views []quickLinkItemView
	var results []quickLinkEntryResult
	seenLink := make(map[string]bool)
	seenMsg := make(map[string]bool)

	// 仅要求是视频即可，单链接随手下不受全局最小体积/时长误杀，方便用户精确拉取指定短视频。
	permissiveVideoRule := ruleengine.Rule{AllowAnimated: true}

	for _, rawToken := range tokens {
		link, err := parseOneTelegramLink(rawToken)
		if err != nil {
			msg := fmt.Sprintf("链接 %q 无效: %v", rawToken, err)
			if !req.AllowPartial {
				return nil, nil, nil, errors.New(msg)
			}
			results = append(results, quickLinkEntryResult{
				RawLink:   rawToken,
				Status:    "invalid",
				ErrorCode: "invalid_link",
				Reason:    err.Error(),
			})
			continue
		}
		linkKey := fmt.Sprintf("%s:%d:%d", strings.ToLower(link.Username), link.ChannelID, link.MsgID)
		if seenLink[linkKey] {
			continue
		}
		seenLink[linkKey] = true

		d, err := s.resolveDialogForLink(ctx, ss, link, &refreshed)
		if err != nil {
			if !req.AllowPartial {
				return nil, nil, nil, err
			}
			results = append(results, quickLinkEntryResult{
				RawLink:   rawToken,
				Status:    "no_access",
				ErrorCode: "dialog_not_joined",
				Reason:    err.Error(),
			})
			continue
		}
		lo, hi := link.MsgID, link.MsgID
		if includeGroup {
			lo = max(1, link.MsgID-9)
			hi = link.MsgID + 9
		}
		var msgs []engine.Message
		if d.PeerKey == "" {
			expRes, expErr := ss.Export(ctx, engine.Interactive, engine.ExportRequest{
				ChatArg: d.TDLChatArg,
				FromID:  lo,
				ToID:    hi,
			})
			if expErr != nil {
				err = expErr
			} else if expRes.DialogID <= 0 {
				err = fmt.Errorf("未在已加入的对话中找到 @%s，请先在 Telegram 订阅或加入该频道", link.Username)
			} else {
				msgs = expRes.Messages
				if dialogs, dErr := s.db.Dialogs(); dErr == nil {
					for _, cd := range dialogs {
						if cd.RawPeerID == expRes.DialogID && (cd.PeerType == "channel" || cd.PeerType == "chat") {
							d = cd
							break
						}
					}
				}
				if d.PeerKey == "" {
					d = store.Dialog{
						PeerKey:    engine.FormatPeerKey("channel", expRes.DialogID),
						PeerType:   "channel",
						RawPeerID:  expRes.DialogID,
						TDLChatArg: strconv.FormatInt(expRes.DialogID, 10),
						Title:      "@" + link.Username,
					}
				}
			}
		} else {
			tempSrc := store.Source{AccountID: ss.UserID(), PeerKey: d.PeerKey, PeerType: d.PeerType, RawPeerID: d.RawPeerID, TDLChatArg: d.TDLChatArg, Title: d.Title}
			msgs, err = poller.Window(ctx, ss, engine.Interactive, tempSrc, lo, hi)
		}
		if err != nil {
			if !req.AllowPartial {
				return nil, nil, nil, err
			}
			results = append(results, quickLinkEntryResult{
				RawLink:   rawToken,
				Status:    "no_access",
				ErrorCode: "message_unavailable",
				Reason:    err.Error(),
			})
			continue
		}
		var targetMsg *engine.Message
		for i := range msgs {
			if msgs[i].MsgID == link.MsgID {
				targetMsg = &msgs[i]
				break
			}
		}
		if targetMsg == nil {
			msg := fmt.Sprintf("未找到消息 #%d（消息可能已删除或无访问权限）", link.MsgID)
			if !req.AllowPartial {
				return nil, nil, nil, errors.New(msg)
			}
			results = append(results, quickLinkEntryResult{
				RawLink:   rawToken,
				Status:    "no_access",
				ErrorCode: "message_unavailable",
				Reason:    msg,
			})
			continue
		}
		var group []engine.Message
		if includeGroup && targetMsg.GroupedID != 0 {
			for _, m := range msgs {
				if m.GroupedID == targetMsg.GroupedID {
					group = append(group, m)
				}
			}
		} else {
			group = []engine.Message{*targetMsg}
		}
		rawGroup := make([]ruleengine.RawMessage, len(group))
		for i, m := range group {
			rawGroup[i] = m.RawMessage
		}
		evals := ruleengine.EvaluateGroup(rawGroup, permissiveVideoRule)
		foundVideo := false
		var entryViews []quickLinkItemView
		allDup := true
		for i, ev := range evals {
			if ev.SkipReason != "" {
				continue
			}
			foundVideo = true
			dedupKey := fmt.Sprintf("%s:%d", d.PeerKey, ev.MsgID)
			if seenMsg[dedupKey] {
				continue
			}
			seenMsg[dedupKey] = true

			// 如果用户已有该频道的订阅路由，优先使用该订阅路由；否则使用全局路由（忽略 whitelist_only 强制拦截，毕竟是用户手动点名下载）。
			effRoute := globalRouting
			baseTarget := defaultTarget
			baseMode := defaultMode
			var sourceID int64
			if existingSrc, err := s.db.SourceByPeer(ss.UserID(), d.PeerKey); err == nil && !existingSrc.Deleted && !existingSrc.IsSystem {
				sourceID = existingSrc.ID
				baseTarget = existingSrc.TargetDir
				baseMode = existingSrc.MediaMode
				if srcCfg, err := ruleengine.ParseSourceRouting(existingSrc.RoutingRulesJSON); err == nil {
					effRoute = ruleengine.EffectiveRouting(srcCfg, globalRouting)
				}
			}
			effRoute.TagIngestMode = "all"
			dec := ruleengine.EvaluateRouting(ev.RawMessage, nil, effRoute)
			dec.SkipReason = ""
			if targetOverride != "" {
				dec.Primary.TargetDir = targetOverride
			}
			if modeOverride != "" {
				dec.Primary.MediaMode = modeOverride
			}
			if catOverride != "" {
				dec.Primary.CategorySubdir = catOverride
			}
			if req.Priority > 0 {
				dec.Primary.Priority = req.Priority
			} else if dec.Primary.Priority == 0 {
				dec.Primary.Priority = 5
			}

			finalTarget := firstStr(dec.Primary.TargetDir, baseTarget)
			finalMode := firstStr(dec.Primary.MediaMode, baseMode)
			_, dupErr := s.db.FindDownloaded(ss.UserID(), d.PeerKey, ev.MsgID)
			alreadyExists := dupErr == nil
			if !alreadyExists {
				allDup = false
			}
			resolved = append(resolved, resolvedQuickItem{dialog: d, result: ev, rawJSON: group[i].JSON, decision: dec})
			tags := ev.Hashtags()
			if tags == nil {
				tags = []string{}
			}
			// 快捷指令也复用这个响应，只提供网盘类型，不返回账号和云端文件夹地址。
			dest := destinationForTask(store.Task{SourceID: sourceID, ResolvedTargetDir: finalTarget, Status: "pending"}, driveCfg, driveErr)
			iv := quickLinkItemView{
				Destination:     taskDestination{Provider: dest.Provider, Issue: dest.Issue},
				PeerKey:         d.PeerKey,
				ChannelTitle:    d.Title,
				MsgID:           ev.MsgID,
				GroupedID:       ev.GroupedID,
				PartIndex:       ev.PartIndex,
				PartTotal:       ev.PartTotal,
				Title:           ev.DisplayTitle(),
				FileName:        ev.FileName,
				FileSize:        ev.Size,
				DurationSec:     ev.DurationSec,
				Width:           ev.Width,
				Height:          ev.Height,
				Tags:            tags,
				MatchedCategory: dec.Primary.CategorySubdir,
				ResolvedTarget:  finalTarget,
				ResolvedMode:    finalMode,
				AlreadyExists:   alreadyExists,
			}
			views = append(views, iv)
			entryViews = append(entryViews, iv)
		}
		if !foundVideo {
			msg := fmt.Sprintf("消息 #%d 不包含可下载的视频文件", link.MsgID)
			if !req.AllowPartial {
				return nil, nil, nil, errors.New(msg)
			}
			results = append(results, quickLinkEntryResult{
				RawLink:   rawToken,
				Status:    "no_video",
				ErrorCode: "no_video",
				Reason:    msg,
			})
			continue
		}
		status := "ready"
		if len(entryViews) > 0 && allDup {
			status = "duplicate"
		}
		results = append(results, quickLinkEntryResult{
			RawLink: rawToken,
			Status:  status,
			Items:   entryViews,
		})
	}
	return resolved, views, results, nil
}

func countFailedQuickResults(results []quickLinkEntryResult) int {
	n := 0
	for _, r := range results {
		if r.Status == "invalid" || r.Status == "no_access" || r.Status == "no_video" {
			n++
		}
	}
	return n
}

func (s *Server) parseQuickDownload(w http.ResponseWriter, r *http.Request) {
	var req quickLinkRequest
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	_, views, results, err := s.resolveQuickItemsDetailed(r.Context(), req)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if views == nil {
		views = []quickLinkItemView{}
	}
	respond(w, M{
		"items":        views,
		"total":        len(views),
		"results":      results,
		"failed_count": countFailedQuickResults(results),
	}, nil)
}

func (s *Server) submitQuickDownload(w http.ResponseWriter, r *http.Request) {
	var req quickLinkRequest
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	items, views, results, err := s.resolveQuickItemsDetailed(r.Context(), req)
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.mu.RLock()
	ss := s.sessions
	defaultTarget := s.settings.DefaultTarget
	defaultMode := firstStr(s.settings.MediaMode, "flat")
	defaultTpl := s.settings.NamingTemplate
	allowedRoots := slices.Clone(s.cfg.AllowedRoots)
	s.mu.RUnlock()
	if ss == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	if defaultTarget == "" && len(allowedRoots) > 0 {
		defaultTarget = allowedRoots[0]
	}

	var taskIDs []int64
	var skippedDup int
	if len(items) > 0 {
		err = s.db.Write(r.Context(), func(tx *store.Tx) error {
			for _, it := range items {
				src, err := tx.EnsureQuickSource(store.Source{
					AccountID:       ss.UserID(),
					PeerKey:         it.dialog.PeerKey,
					PeerType:        it.dialog.PeerType,
					RawPeerID:       it.dialog.RawPeerID,
					TDLChatArg:      it.dialog.TDLChatArg,
					Title:           firstStr(it.dialog.Title, "单链接下载"),
					Username:        it.dialog.Username,
					TargetDir:       defaultTarget,
					MediaMode:       defaultMode,
					NamingTemplate:  defaultTpl,
					PollIntervalSec: 300,
				})
				if err != nil {
					return err
				}
				task := poller.TaskFromDecision(src, it.result, it.rawJSON, it.decision, allowedRoots)
				id, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: task})
				if errors.Is(err, store.ErrDuplicate) {
					skippedDup++
					continue
				}
				if err != nil {
					return err
				}
				taskIDs = append(taskIDs, id)
			}
			return nil
		})
		if err != nil {
			fail(w, 409, err)
			return
		}
		if counts, e := s.db.TaskCounts(); e == nil {
			s.hub.broadcast("task_status", M{"counts": counts})
		}
	}
	if views == nil {
		views = []quickLinkItemView{}
	}
	respond(w, M{
		"enqueued":          len(taskIDs),
		"skipped_duplicate": skippedDup,
		"task_ids":          taskIDs,
		"items":             views,
		"results":           results,
		"failed_count":      countFailedQuickResults(results),
	}, nil)
}

func (s *Server) quickDownloadWebhook(w http.ResponseWriter, r *http.Request) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if len(authHeader) <= len(prefix) || !strings.EqualFold(authHeader[:len(prefix)], prefix) {
		fail(w, 401, errors.New("缺少 Bearer 访问令牌"))
		return
	}
	rawToken := strings.TrimSpace(authHeader[len(prefix):])
	row, err := s.db.Setting(quickTokenHashKey)
	if err != nil || row.Value == "" {
		fail(w, 401, errors.New("未启用快捷下载 API 令牌"))
		return
	}
	sum := sha256.Sum256([]byte(rawToken))
	gotHex := hex.EncodeToString(sum[:])
	if len(gotHex) != len(row.Value) || subtle.ConstantTimeCompare([]byte(gotHex), []byte(row.Value)) != 1 {
		fail(w, 401, errors.New("快捷下载令牌无效"))
		return
	}
	s.submitQuickDownload(w, r)
}

func (s *Server) getQuickTokenStatus(w http.ResponseWriter, r *http.Request) {
	hashRow, err := s.db.Setting(quickTokenHashKey)
	enabled := err == nil && hashRow.Value != ""
	hint := ""
	if enabled {
		if h, e := s.db.Setting(quickTokenHintKey); e == nil {
			hint = h.Value
		}
	}
	respond(w, M{"enabled": enabled, "hint": hint, "updated_at": hashRow.UpdatedAt}, nil)
}

func (s *Server) rotateQuickToken(w http.ResponseWriter, r *http.Request) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		fail(w, 500, err)
		return
	}
	plainToken := "tgdl_" + base64.RawURLEncoding.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(plainToken))
	hashHex := hex.EncodeToString(sum[:])
	hint := plainToken[:10] + "…" + plainToken[len(plainToken)-4:]
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		if e := tx.SaveSetting(store.Setting{Key: quickTokenHashKey, Value: hashHex}); e != nil {
			return e
		}
		return tx.SaveSetting(store.Setting{Key: quickTokenHintKey, Value: hint})
	})
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, M{"enabled": true, "hint": hint, "plain_secret": plainToken}, nil)
}

func (s *Server) revokeQuickToken(w http.ResponseWriter, r *http.Request) {
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		if e := tx.DeleteSetting(quickTokenHashKey); e != nil {
			return e
		}
		return tx.DeleteSetting(quickTokenHintKey)
	})
	if err != nil {
		fail(w, 500, err)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	respond(w, M{"enabled": false, "hint": ""}, nil)
}
