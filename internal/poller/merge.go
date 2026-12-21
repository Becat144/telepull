package poller

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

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
	eff := m.effectiveRouting()
	raw := make([]ruleengine.RawMessage, len(m.tail))
	for i, v := range m.tail {
		raw[i] = v.RawMessage
	}
	for i, v := range ruleengine.EvaluateGroup(raw, m.Rule) {
		if v.SkipReason != "" {
			m.Stats.Skipped[v.SkipReason]++
			continue
		}
		ctxTags := m.activeContextTags(v.Date, eff)
		dec := ruleengine.EvaluateRouting(v.RawMessage, ctxTags, eff)
		if dec.SkipReason != "" {
			m.Stats.Skipped[dec.SkipReason]++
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
		if eff.SavedContextTag.Enabled && m.Source.PeerType == "saved" && v.GroupedID == 0 {
			if tags, isReset, ok := ruleengine.IsPureTagTextMessage(v.RawMessage, eff.SavedContextTag.ResetTags); ok {
				if isReset {
					m.ctxState = store.ContextTagState{}
				} else {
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
