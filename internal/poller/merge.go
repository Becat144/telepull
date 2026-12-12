package poller

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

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
	Source store.Source
	JobID  int64
	Rule   ruleengine.Rule
	Stats  Stats
	tail   []engine.Message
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
		SourceID:       src.ID,
		AccountID:      src.AccountID,
		PeerKey:        src.PeerKey,
		MsgID:          v.MsgID,
		GroupedID:      v.GroupedID,
		PartIndex:      int64(v.PartIndex),
		PartTotal:      int64(v.PartTotal),
		TGFileUniqueID: v.FileUniqueID(),
		FileName:       v.FileName,
		FileSize:       v.Size,
		DurationSec:    v.DurationSec,
		Width:          int64(v.Width),
		Height:         int64(v.Height),
		MIMEType:       v.MIMEType,
		Caption:        v.Caption,
		MsgDate:        v.Date,
		TDLMsgJSON:     raw,
	}
}

func (m *Merge) flush(tx *store.Tx) error {
	if len(m.tail) == 0 {
		return nil
	}
	raw := make([]ruleengine.RawMessage, len(m.tail))
	for i, v := range m.tail {
		raw[i] = v.RawMessage
	}
	for i, v := range ruleengine.EvaluateGroup(raw, m.Rule) {
		if v.SkipReason != "" {
			m.Stats.Skipped[v.SkipReason]++
			continue
		}
		m.Stats.Matched++
		m.Stats.Bytes += v.Size
		if tx == nil {
			continue
		}
		a := TaskFromResult(m.Source, v, m.tail[i].JSON)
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
