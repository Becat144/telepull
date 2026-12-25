package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
)

type driveQuotaCache struct {
	sync.Mutex
	entries map[string]quotaEntry
}

type quotaEntry struct {
	ID      string  `json:"id"`
	Email   string  `json:"email"`
	Used    uint64  `json:"used"`
	Total   *uint64 `json:"total"`
	Failed  bool    `json:"failed"`
	expires time.Time
}

// 仅总览单独查询，避免让网盘授权和网络延迟阻塞常规状态轮询。
func (s *Server) getDriveQuotas(w http.ResponseWriter, r *http.Request) {
	cache := &s.driveQuotas
	cache.Lock()
	defer cache.Unlock()
	svc := s.driveService()
	cfg, err := svc.Load()
	if err != nil {
		fail(w, 500, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	next := make(map[string]quotaEntry)
	result := []quotaEntry{}
	for _, acc := range cfg.Accounts {
		if acc.Provider != drive.ProviderGoogle {
			continue
		}
		entry := cache.entries[acc.ID]
		if entry.Email != acc.Email || time.Now().After(entry.expires) {
			q, err := svc.GoogleQuota(ctx, acc)
			if r.Context().Err() != nil {
				return
			}
			entry = quotaEntry{ID: acc.ID, Email: acc.Email, Used: q.Usage, Total: q.Limit, Failed: err != nil, expires: time.Now().Add(5 * time.Minute)}
			if err != nil {
				entry.expires = time.Now().Add(30 * time.Second)
			}
		}
		next[acc.ID] = entry
		result = append(result, entry)
	}
	cache.entries = next
	w.Header().Set("Cache-Control", "no-store")
	respond(w, result, nil)
}
