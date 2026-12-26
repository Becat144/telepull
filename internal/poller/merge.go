package poller

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Stats struct {
	Scanned, Matched, Bytes int64
	Skipped                 map[ruleengine.SkipReason]int64
}

// Merge 按来源和作业隔离缓冲。预览仅保留最后一组；实盘在调用方的游标事务内读写。
type Merge struct {
	Source        store.Source
	JobID         int64
	Rule          ruleengine.Rule
	GlobalRouting ruleengine.RoutingConfig
	OverrideRoute *ruleengine.RoutingConfig
	AllowedRoots  []string
	Stats         Stats
	tail          []engine.Message
	ctxLoaded     bool
	ctxState      store.ContextTagState
	scope         ruleengine.SourceScope
	adPolicy      ruleengine.AdPolicy
	scopeLoaded   bool
	ruleRev       string
	savedCfg      SavedCommandsConfig
	savedLoaded   bool
	pendingCmds   []savedCommand
	cmdHook       func(cmd string, msgID int64)
	// Collect 非空时进入明细收集模式：只评估不入队，供选择计划构建（#07）。
	Collect func(CollectItem)
	// RealtimePoll 标记实时轮询分支；收藏夹指令仅在该分支识别（#17）。
	RealtimePoll bool
	// Excluded 是收集模式下的主动回收排除集合，避免逐条查库。
	Excluded map[int64]bool
	// TemplateHits 在只读模式下返回规范化文案的七日累计频次。
	TemplateHits func(ruleengine.RawMessage) int64
}

// CollectItem 是明细收集模式的单条判定结果。
type CollectItem struct {
	Result     ruleengine.RuleResult
	RawJSON    string
	Decision   ruleengine.RoutingDecision
	SkipReason ruleengine.SkipReason
	AdScore    int
	AdReasons  []string
}

// SavedCommandsConfig 是收藏夹实时指令开关（#17），与 app_settings 的 saved_commands_v1 对应。
type SavedCommandsConfig struct {
	Enabled     bool  `json:"enabled"`
	AllowPause  bool  `json:"allow_pause"`
	AllowResume bool  `json:"allow_resume"`
	AllowStatus bool  `json:"allow_status"`
	MinMsgID    int64 `json:"min_msg_id"`
}

type savedCommand struct {
	cmd   string
	msgID int64
}

// SavedCommandAction 将保留指令映射为回执动作名；非保留指令返回空串。
func SavedCommandAction(cmd string) string {
	switch cmd {
	case "#暂停":
		return "pause"
	case "#继续":
		return "resume"
	case "#状态":
		return "status"
	}
	return ""
}

// IsSavedCommandText 判断消息是否为独占一行的保留指令纯文本；转发、编辑、媒体与合集消息一律排除。
func IsSavedCommandText(m ruleengine.RawMessage) (string, bool) {
	if m.IsForwarded || m.EditDate > 0 || m.GroupedID != 0 {
		return "", false
	}
	if m.Video || m.Animated || m.DocumentID != 0 || m.Size > 0 || strings.HasPrefix(strings.ToLower(m.MIMEType), "video/") {
		return "", false
	}
	switch strings.TrimSpace(m.Caption) {
	case "#暂停", "#继续", "#状态":
		return strings.TrimSpace(m.Caption), true
	}
	return "", false
}

// reservedCommandTag 判断标签是否为保留指令，禁止作为上下文标签继承。
func reservedCommandTag(tag string) bool {
	return SavedCommandAction("#"+strings.TrimPrefix(strings.TrimSpace(tag), "#")) != ""
}

func (m *Merge) ensureScope() {
	if m.scopeLoaded {
		return
	}
	m.scopeLoaded = true
	if strings.TrimSpace(m.Source.ScopeJSON) != "" {
		_ = json.Unmarshal([]byte(m.Source.ScopeJSON), &m.scope)
	}
	if strings.TrimSpace(m.Source.AdPolicyJSON) != "" {
		_ = json.Unmarshal([]byte(m.Source.AdPolicyJSON), &m.adPolicy)
	}
	sum := sha256.Sum256([]byte(m.Source.FilterRulesJSON + "|" + m.Source.RoutingRulesJSON + "|" + m.Source.ScopeJSON + "|" + m.Source.AdPolicyJSON))
	m.ruleRev = hex.EncodeToString(sum[:8])
}

func (m *Merge) ensureSavedConfig(tx *store.Tx) {
	if m.savedLoaded {
		return
	}
	m.savedLoaded = true
	if tx == nil {
		return
	}
	if row, err := tx.Setting("saved_commands_v1"); err == nil && row.Value != "" {
		_ = json.Unmarshal([]byte(row.Value), &m.savedCfg)
	}
}

// recordSkip 仅在正式事务中合并跳过事件；预览（tx 为空）不污染正式列表。
func (m *Merge) recordSkip(tx *store.Tx, raw ruleengine.RawMessage, reason ruleengine.SkipReason, details map[string]any) {
	if tx == nil || reason == "" {
		return
	}
	body, err := json.Marshal(details)
	if err != nil {
		body = []byte("{}")
	}
	_ = tx.UpsertSkipEvent(store.SkipEvent{
		AccountID:      m.Source.AccountID,
		SourceID:       m.Source.ID,
		PeerKey:        m.Source.PeerKey,
		MsgID:          raw.MsgID,
		FileName:       raw.FileName,
		CaptionExcerpt: excerptRunes(raw.Caption, 200),
		Size:           raw.Size,
		DurationSec:    raw.DurationSec,
		Width:          int64(raw.Width),
		Height:         int64(raw.Height),
		Reason:         string(reason),
		RuleRev:        m.ruleRev,
		DetailsJSON:    string(body),
	})
}

func excerptRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// MessageRevision 生成排除浏览量等易变值的消息版本摘要，供目录与编辑校验共用。
func MessageRevision(m ruleengine.RawMessage) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%d|%s", ruleengine.NormalizeAdCaption(m.Caption), m.DocumentID, m.Size, m.GroupedID, m.FileName)))
	return hex.EncodeToString(sum[:16])
}

// ExcerptRunes 截断文案摘要，供目录与跳过事件复用。
func ExcerptRunes(s string, n int) string { return excerptRunes(s, n) }

// captureSubtitle 在非视频过滤前收集外挂字幕附件摘要（#36）。
func (m *Merge) captureSubtitle(tx *store.Tx, raw ruleengine.RawMessage) {
	if tx == nil {
		return
	}
	stem, ext, lang, ok := ruleengine.IsSubtitleAttachment(raw)
	if !ok {
		return
	}
	v := store.SubtitleCandidate{
		AccountID: m.Source.AccountID,
		SourceID:  m.Source.ID,
		PeerKey:   m.Source.PeerKey,
		MsgID:     raw.MsgID,
		GroupedID: raw.GroupedID,
		ReplyTo:   raw.ReplyToMsgID,
		FileName:  raw.FileName,
		Stem:      stem,
		Ext:       ext,
		Lang:      lang,
		Size:      raw.Size,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour).Unix(),
	}
	_ = tx.SaveSubtitleCandidate(&v)
}

// evaluateAd 更新本地模板频次并执行广告判定；observe 只记分不拦截。
func (m *Merge) evaluateAd(tx *store.Tx, raw ruleengine.RawMessage) (int, []string, ruleengine.SkipReason) {
	mode := strings.ToLower(strings.TrimSpace(m.adPolicy.Mode))
	if mode == "" || mode == "disabled" {
		return 0, nil, ""
	}
	hash := ruleengine.AdTemplateHash(raw.Caption)
	day := time.Unix(raw.Date, 0).UTC().Format("2006-01-02")
	hits := int64(1)
	if tx != nil {
		_ = tx.BumpAdTemplate(m.Source.AccountID, m.Source.ID, day, hash, excerptRunes(ruleengine.NormalizeAdCaption(raw.Caption), 120))
		if n, err := tx.AdTemplateHits7d(m.Source.AccountID, m.Source.ID, day, hash); err == nil {
			hits = n
		}
	} else if m.TemplateHits != nil {
		// 预览与明细收集不写库，用只读快照估计模板频次。
		hits = m.TemplateHits(raw) + 1
	}
	return ruleengine.EvaluateAd(raw, m.adPolicy, int(hits))
}

func (m *Merge) effectiveRouting() ruleengine.RoutingConfig {
	global := m.GlobalRouting
	if global.RoutingMode == "" && global.TagIngestMode == "" && global.FallbackMode == "" && len(global.Rules) == 0 {
		global = ruleengine.DefaultRoutingConfig()
	}
	if m.OverrideRoute != nil {
		return ruleengine.EffectiveRouting(*m.OverrideRoute, global)
	}
	srcCfg, err := ruleengine.ParseSourceRouting(m.Source.RoutingRulesJSON)
	if err != nil {
		srcCfg = ruleengine.DefaultRoutingConfig()
	}
	return ruleengine.EffectiveRouting(srcCfg, global)
}

func (m *Merge) ensureContextState() {
	if m.ctxLoaded {
		return
	}
	m.ctxLoaded = true
	if m.Source.ContextTagJSON != "" {
		_ = json.Unmarshal([]byte(m.Source.ContextTagJSON), &m.ctxState)
	}
}

func (m *Merge) Origin() string {
	if m.JobID != 0 {
		return fmt.Sprintf("scan:%d", m.JobID)
	}
	return fmt.Sprintf("poll:%d", m.Source.ID)
}

// TaskFromResult 让轮询、扫描和已清理记录的强制重下共用消息映射。
func TaskFromResult(src store.Source, v ruleengine.RuleResult, raw string) store.Task {
	return store.Task{
		SourceID:        src.ID,
		AccountID:       src.AccountID,
		PeerKey:         src.PeerKey,
		MsgID:           v.MsgID,
		GroupedID:       v.GroupedID,
		PartIndex:       int64(v.PartIndex),
		PartTotal:       int64(v.PartTotal),
		TGFileUniqueID:  v.FileUniqueID(),
		FileName:        v.FileName,
		FileSize:        v.Size,
		DurationSec:     v.DurationSec,
		Width:           int64(v.Width),
		Height:          int64(v.Height),
		MIMEType:        v.MIMEType,
		Caption:         v.Caption,
		MsgDate:         v.Date,
		CodecHint:       v.CodecHint,
		TDLMsgJSON:      raw,
		MatchedTagsJSON: "[]",
		NFOGenresJSON:   "[]",
		ExtraTagsJSON:   "[]",
	}
}

// TaskFromDecision 将路由规则命中快照固化到任务记录中。
func TaskFromDecision(src store.Source, v ruleengine.RuleResult, raw string, dec ruleengine.RoutingDecision, allowedRoots []string) store.Task {
	a := TaskFromResult(src, v, raw)
	a.MatchedRuleName = dec.Primary.RuleName
	a.ResolvedCategory = dec.Primary.CategorySubdir
	a.ResolvedMediaMode = dec.Primary.MediaMode
	a.ResolvedTemplate = dec.Primary.NamingTemplate
	if dec.Primary.Priority > 0 {
		a.Priority = dec.Primary.Priority
	}
	if dec.Primary.TargetDir != "" {
		if len(allowedRoots) == 0 {
			a.ResolvedTargetDir = dec.Primary.TargetDir
		} else if real, err := config.ValidateAllowedPath(dec.Primary.TargetDir, allowedRoots); err == nil {
			a.ResolvedTargetDir = real
		}
	}
	tags := dec.MatchedTags
	if len(tags) == 0 {
		tags = dec.EffectiveTags
	}
	if b, err := json.Marshal(tags); err == nil && len(tags) > 0 {
		a.MatchedTagsJSON = string(b)
	}
	if b, err := json.Marshal(dec.Primary.NFOGenres); err == nil && len(dec.Primary.NFOGenres) > 0 {
		a.NFOGenresJSON = string(b)
	}
	if b, err := json.Marshal(dec.Primary.ExtraNFOTags); err == nil && len(dec.Primary.ExtraNFOTags) > 0 {
		a.ExtraTagsJSON = string(b)
	}
	return a
}

func (m *Merge) activeContextTags(msgDate int64, eff ruleengine.RoutingConfig) []string {
	if !eff.SavedContextTag.Enabled || m.Source.PeerType != "saved" {
		return nil
	}
	m.ensureContextState()
	if len(m.ctxState.Tags) == 0 {
		return nil
	}
	if m.ctxState.AnchorDate > 0 && msgDate < m.ctxState.AnchorDate {
		return nil
	}
	if m.ctxState.ExpiresAt > 0 && msgDate > m.ctxState.ExpiresAt {
		return nil
	}
	return m.ctxState.Tags
}

func (m *Merge) flush(tx *store.Tx) error {
	if len(m.tail) == 0 {
		return nil
	}
	m.ensureScope()
	eff := m.effectiveRouting()
	raw := make([]ruleengine.RawMessage, len(m.tail))
	for i, v := range m.tail {
		raw[i] = v.RawMessage
	}
	// 先逐条收集字幕候选并执行范围、回收排除与广告判定，再进入物理过滤与路由。
	preSkip := make(map[int64]ruleengine.SkipReason)
	adDetails := make(map[int64]map[string]any)
	for _, msg := range m.tail {
		m.captureSubtitle(tx, msg.RawMessage)
	}
	results := ruleengine.EvaluateGroup(raw, m.Rule)
	for _, v := range results {
		if v.SkipReason == ruleengine.SkipNotVideo {
			continue
		}
		if m.Excluded != nil {
			if m.Excluded[v.MsgID] {
				preSkip[v.MsgID] = "retention_excluded"
				continue
			}
		} else if tx != nil {
			if excluded, err := tx.RetentionExcluded(m.Source.AccountID, m.Source.PeerKey, v.MsgID); err == nil && excluded {
				preSkip[v.MsgID] = "retention_excluded"
				continue
			}
		}
		if !m.scope.Empty() {
			if reason := m.scope.EvaluateScope(v.RawMessage, false); reason != "" {
				preSkip[v.MsgID] = reason
				continue
			}
		}
		score, reasons, adSkip := m.evaluateAd(tx, v.RawMessage)
		if score > 0 || len(reasons) > 0 {
			adDetails[v.MsgID] = map[string]any{"ad_score": score, "ad_reasons": reasons, "ad_mode": m.adPolicy.Mode}
		}
		if adSkip != "" {
			preSkip[v.MsgID] = adSkip
		}
	}
	for i, v := range results {
		if m.Collect != nil {
			if v.SkipReason == ruleengine.SkipNotVideo {
				continue
			}
			item := CollectItem{Result: v, RawJSON: m.tail[i].JSON, SkipReason: preSkip[v.MsgID]}
			if item.SkipReason == "" {
				item.SkipReason = v.SkipReason
			}
			if d, ok := adDetails[v.MsgID]; ok {
				if score, ok := d["ad_score"].(int); ok {
					item.AdScore = score
				}
				if reasons, ok := d["ad_reasons"].([]string); ok {
					item.AdReasons = reasons
				}
			}
			if item.SkipReason == "" {
				ctxTags := m.activeContextTags(v.Date, eff)
				item.Decision = ruleengine.EvaluateRouting(v.RawMessage, ctxTags, eff)
				item.SkipReason = item.Decision.SkipReason
			}
			if item.SkipReason == "" {
				m.Stats.Matched++
				m.Stats.Bytes += v.Size
			} else {
				m.Stats.Skipped[item.SkipReason]++
			}
			m.Collect(item)
			continue
		}
		if reason, ok := preSkip[v.MsgID]; ok {
			m.Stats.Skipped[reason]++
			m.recordSkip(tx, v.RawMessage, reason, adDetails[v.MsgID])
			continue
		}
		if v.SkipReason != "" {
			m.Stats.Skipped[v.SkipReason]++
			if v.SkipReason != ruleengine.SkipNotVideo {
				m.recordSkip(tx, v.RawMessage, v.SkipReason, adDetails[v.MsgID])
			}
			continue
		}
		ctxTags := m.activeContextTags(v.Date, eff)
		dec := ruleengine.EvaluateRouting(v.RawMessage, ctxTags, eff)
		if dec.SkipReason != "" {
			m.Stats.Skipped[dec.SkipReason]++
			m.recordSkip(tx, v.RawMessage, dec.SkipReason, adDetails[v.MsgID])
			continue
		}
		m.Stats.Matched++
		m.Stats.Bytes += v.Size
		if tx == nil {
			continue
		}
		a := TaskFromDecision(m.Source, v, m.tail[i].JSON, dec, m.AllowedRoots)
		if m.JobID != 0 {
			a.ScanJobID = &m.JobID
		}
		if _, e := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: a}); errors.Is(e, store.ErrDuplicate) {
			m.Stats.Matched--
			m.Stats.Bytes -= v.Size
			m.Stats.Skipped["duplicate"]++
			m.recordSkip(tx, v.RawMessage, "duplicate", adDetails[v.MsgID])
		} else if e != nil {
			return e
		}
	}
	m.tail = nil
	return nil
}

func (m *Merge) Apply(tx *store.Tx, msgs []engine.Message, final bool, now int64) error {
	if m.Stats.Skipped == nil {
		m.Stats.Skipped = make(map[ruleengine.SkipReason]int64)
	}
	var saved store.MediaGroup
	if tx != nil {
		m.tail = nil
		gs, e := tx.Groups(m.Source.ID)
		if e != nil {
			return e
		}
		for _, g := range gs {
			if g.Origin == m.Origin() {
				saved = g
				if e = json.Unmarshal([]byte(g.MessagesJSON), &m.tail); e != nil {
					return e
				}
				break
			}
		}
	}
	m.ensureContextState()
	eff := m.effectiveRouting()
	slices.SortFunc(msgs, func(a, b engine.Message) int { return cmp.Compare(a.MsgID, b.MsgID) })
	dirty := false
	for _, v := range msgs {
		m.Stats.Scanned++
		if n := len(m.tail); n > 0 {
			prev := m.tail[n-1]
			if v.MsgID <= prev.MsgID {
				return errors.New("消息 ID 重复或游标回退")
			}
			if v.GroupedID != prev.GroupedID {
				if e := m.flush(tx); e != nil {
					return e
				}
			}
		}
		// 收藏夹实时指令识别必须先于标签继承：保留指令不得写入上下文标签。
		if cmd, isCmd := IsSavedCommandText(v.RawMessage); isCmd && m.RealtimePoll && m.JobID == 0 && m.Source.PeerType == "saved" {
			m.ensureSavedConfig(tx)
			action := SavedCommandAction(cmd)
			allowed := m.savedCfg.Enabled && v.MsgID > m.savedCfg.MinMsgID &&
				(action == "pause" && m.savedCfg.AllowPause || action == "resume" && m.savedCfg.AllowResume || action == "status" && m.savedCfg.AllowStatus)
			if tx != nil && allowed {
				fresh, e := tx.RecordCommandReceiptOnce(store.CommandReceipt{
					Channel:    "saved",
					ExternalID: fmt.Sprintf("%s:%d", m.Source.PeerKey, v.MsgID),
					AccountID:  m.Source.AccountID,
					Action:     action,
					ResultJSON: `{"state":"pending"}`,
				})
				if e != nil {
					return e
				}
				if fresh {
					m.pendingCmds = append(m.pendingCmds, savedCommand{cmd: cmd, msgID: v.MsgID})
				}
			}
			continue
		}
		if eff.SavedContextTag.Enabled && m.Source.PeerType == "saved" && v.GroupedID == 0 {
			if tags, isReset, ok := ruleengine.IsPureTagTextMessage(v.RawMessage, eff.SavedContextTag.ResetTags); ok {
				if isReset {
					m.ctxState = store.ContextTagState{}
				} else {
					tags = slices.DeleteFunc(slices.Clone(tags), reservedCommandTag)
					if len(tags) == 0 {
						m.tail = append(m.tail, v)
						dirty = true
						if e := m.flush(tx); e != nil {
							return e
						}
						continue
					}
					ttl := int64(eff.SavedContextTag.TTLMinutes)
					if ttl <= 0 {
						ttl = 10
					}
					m.ctxState = store.ContextTagState{
						Tags:        tags,
						AnchorMsgID: v.MsgID,
						AnchorDate:  v.Date,
						ExpiresAt:   v.Date + ttl*60,
					}
				}
				if tx != nil && m.JobID == 0 {
					rawCtx := ""
					if len(m.ctxState.Tags) > 0 {
						if b, err := json.Marshal(m.ctxState); err == nil {
							rawCtx = string(b)
						}
					}
					if e := tx.UpdateContextTag(m.Source.ID, rawCtx); e != nil {
						return e
					}
				}
			}
		}
		m.tail = append(m.tail, v)
		dirty = true
		if v.GroupedID == 0 {
			if e := m.flush(tx); e != nil {
				return e
			}
		}
	}
	if final || m.JobID == 0 && !dirty && now-saved.LastSeenAt >= 15 {
		if e := m.flush(tx); e != nil {
			return e
		}
	}
	if tx == nil {
		return nil
	}
	if saved.ID != 0 && (len(m.tail) == 0 || m.tail[0].GroupedID != saved.GroupedID) {
		if e := tx.DeleteGroup(saved.ID); e != nil {
			return e
		}
		saved = store.MediaGroup{}
	}
	if len(m.tail) > 0 && dirty {
		b, e := json.Marshal(m.tail)
		if e != nil {
			return e
		}
		saved.SourceID = m.Source.ID
		saved.PeerKey = m.Source.PeerKey
		saved.GroupedID = m.tail[0].GroupedID
		saved.Origin = m.Origin()
		saved.MessagesJSON = string(b)
		return tx.SaveGroupAt(&saved, now)
	}
	return nil
}

// SavedCommand 是已随轮询事务落回执的待执行指令。
type SavedCommand struct {
	Cmd   string
	MsgID int64
}

// DrainCommands 取出已随事务提交的待执行指令，供轮询器在提交成功后触发回调。
func (m *Merge) DrainCommands() []SavedCommand {
	cmds := m.pendingCmds
	m.pendingCmds = nil
	out := make([]SavedCommand, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, SavedCommand{Cmd: c.cmd, MsgID: c.msgID})
	}
	return out
}
