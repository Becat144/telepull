package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type clientWS struct {
	owner string
	conn  *websocket.Conn
	out   chan []byte
}

type hub struct {
	mu      sync.Mutex
	clients map[*clientWS]bool
}

func (h *hub) count(owner string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for c := range h.clients {
		if owner == "" || c.owner == owner {
			n++
		}
	}
	return n
}

func (h *hub) disconnect(owner string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if owner == "" || c.owner == owner {
			_ = c.conn.Close()
			delete(h.clients, c)
		}
	}
}

func (h *hub) private(owner, kind string, data any) {
	if owner == "" || !strings.HasPrefix(kind, "login_") {
		return
	}
	h.send(owner, kind, data)
}

func (h *hub) broadcast(kind string, data any) {
	switch kind {
	case "task_progress", "task_status", "scan_progress", "poll_event", "disk_warning":
		h.send("", kind, data)
	}
}

func (h *hub) send(owner, kind string, data any) {
	b, e := json.Marshal(M{"type": kind, "data": data})
	if e != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if owner != "" && c.owner != owner {
			continue
		}
		select {
		case c.out <- b:
		default:
			_ = c.conn.Close()
			delete(h.clients, c)
		}
	}
}

func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || !auth.CheckOrigin(r) {
		fail(w, 403, errors.New("WebSocket 只允许同源连接"))
		return
	}
	token, _ := r.Cookie(auth.CookieName)
	up := websocket.Upgrader{
		HandshakeTimeout: 5 * time.Second,
		CheckOrigin:      auth.CheckOrigin,
	}
	// 在握手应答前取得锁，避免浏览器收到 101 后立即发起登录时丢失首帧。
	s.hub.mu.Lock()
	conn, e := up.Upgrade(w, r, nil)
	if e != nil {
		s.hub.mu.Unlock()
		return
	}
	defer conn.Close()
	c := &clientWS{owner: auth.SessionID(r.Context()), conn: conn, out: make(chan []byte, 32)}
	s.hub.clients[c] = true
	s.hub.mu.Unlock()
	s.mu.RLock()
	activeFlow := s.flow
	s.mu.RUnlock()
	if activeFlow != nil && activeFlow.owner == c.owner {
		activeFlow.stopGrace()
		if kind, data := activeFlow.lastEvent(); kind != "" {
			if b, err := json.Marshal(M{"type": kind, "data": data}); err == nil {
				select {
				case c.out <- b:
				default:
				}
			}
		}
	}
	defer func() {
		s.hub.mu.Lock()
		delete(s.hub.clients, c)
		s.hub.mu.Unlock()
		if s.hub.count(c.owner) == 0 {
			s.mu.RLock()
			curFlow := s.flow
			s.mu.RUnlock()
			if curFlow != nil && curFlow.owner == c.owner {
				curFlow.scheduleGrace(20*time.Second, func() {
					if s.hub.count(c.owner) == 0 {
						curFlow.cancel()
						if curFlow.session != nil {
							curFlow.session.Cancel()
						}
					}
				})
			}
		}
	}()
	conn.SetReadLimit(1024)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
		conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(65 * time.Second)) })
		for {
			if _, _, e := conn.ReadMessage(); e != nil {
				return
			}
		}
	}()
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		var b []byte
		kind := websocket.TextMessage
		select {
		case <-done:
			return
		case <-s.ctx.Done():
			return
		case <-tick.C:
			kind = websocket.PingMessage
		case b = <-c.out:
		}
		// 发送前重新校验，覆盖外部 CLI 重置、绝对过期及握手和撤销之间的竞争。
		if _, e = s.auth.Verify(token.Value); e != nil {
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if conn.WriteMessage(kind, b) != nil {
			return
		}
	}
}

type progress struct {
	store.Transfer
	Speed int64 `json:"speed_bps"`
	ETA   int64 `json:"eta_sec"`
}

func (s *Server) monitor() {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	prev := map[int64]store.Transfer{}
	last := time.Now()
	counts, _ := s.db.TaskCounts()
	var sources []store.Source
	var volumes []volumeInfo
	var nextDisk, nextRebind, maintenance time.Time
	low := -1
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-tick.C:
			current, e := s.db.Transfers()
			if e != nil {
				continue
			}
			next := map[int64]store.Transfer{}
			updates := make([]progress, 0, len(current))
			var speed int64
			for _, a := range current {
				item := progress{Transfer: a, ETA: -1}
				if old, ok := prev[a.ID]; ok && a.Downloaded > old.Downloaded && now.After(last) {
					item.Speed = int64(float64(a.Downloaded-old.Downloaded) / now.Sub(last).Seconds())
					if item.Speed > 0 {
						item.ETA = max(0, (a.Size-a.Downloaded)/item.Speed)
					}
				}
				speed += item.Speed
				updates = append(updates, item)
				next[a.ID] = a
			}
			s.speed.Store(speed)
			if len(current) > 0 || len(prev) > 0 {
				s.hub.broadcast("task_progress", updates)
			}
			last = now
			if n, e := s.db.TaskCounts(); e == nil {
				changed := !reflect.DeepEqual(n, counts)
				for id, old := range prev {
					if next[id].Status == old.Status {
						continue
					}
					if row, err := s.db.Task(id); err == nil {
						s.hub.broadcast("task_status", M{"task_id": id, "status": row.Status, "pause_reason": row.PauseReason, "counts": n})
						changed = false
					}
				}
				if changed && counts != nil {
					s.hub.broadcast("task_status", M{"counts": n})
				}
				counts = n
			}
			prev = next
			if rows, e := s.db.Sources(); e == nil && !reflect.DeepEqual(rows, sources) {
				for i, a := range rows {
					if i >= len(sources) || !reflect.DeepEqual(a, sources[i]) {
						s.hub.broadcast("poll_event", M{"source_id": a.ID, "last_seen_msg_id": a.LastSeenMsgID, "last_polled_at": a.LastPolledAt})
					}
				}
				sources = rows
			}
			if now.After(nextDisk) && s.mu.TryRLock() {
				nextDisk = now.Add(15 * time.Second)
				v := s.volumes()
				s.mu.RUnlock()
				n, _ := s.db.DiskPaused()
				if low != n || !sameWarnings(v, volumes) {
					s.hub.broadcast("disk_warning", M{"volumes": v, "paused": n})
					if n > 0 && s.notifier != nil {
						s.notifier.NotifyAlert("disk_low", "TG 视频下载器 · 存储空间不足", fmt.Sprintf("检测到磁盘剩余空间低于预留水位，已有 %d 个下载任务自动暂停。", n), 2*time.Hour)
					}
				}
				low = n
				volumes = v
			}
			if now.After(nextRebind) {
				nextRebind = now.Add(5 * time.Second)
				s.scheduleRebind("巡检发现代理已就绪，自动重连 Telegram 会话")
			}
			if now.After(maintenance) {
				maintenance = now.Add(6 * time.Hour)
				_ = s.db.Write(s.ctx, func(tx *store.Tx) error { return tx.DeleteAuditBefore(now.AddDate(0, 0, -30).Unix()) })
				if len(current) == 0 {
					_ = s.db.Checkpoint()
				}
			}
		}
	}
}

func sameWarnings(a, b []volumeInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i, v := range a {
		if v.Warning != b[i].Warning {
			return false
		}
	}
	return true
}

func (s *Server) scanEvent(j store.ScanJob) {
	s.hub.broadcast("scan_progress", M{"id": j.ID, "source_id": j.SourceID, "status": j.Status, "scanned_count": j.ScannedCount, "matched_count": j.MatchedCount, "skipped_count": j.SkippedCount, "skipped": scanner.SkipReasons(j), "cursor_msg_id": j.CursorMsgID, "upper_bound_msg_id": j.UpperBoundMsgID})
}
