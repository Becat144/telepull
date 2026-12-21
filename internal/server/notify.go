package server

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/notify"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const notifySettingKey = "notify_config"

func (s *Server) registerNotifications(m *http.ServeMux) {
	m.HandleFunc("GET /api/notifications", s.getNotifications)
	m.HandleFunc("PUT /api/notifications", s.putNotifications)
	m.HandleFunc("POST /api/notifications/test", s.testNotifications)
}

func (s *Server) loadNotifyConfig() (notify.Config, error) {
	row, err := s.db.Setting(notifySettingKey)
	if errors.Is(err, sql.ErrNoRows) {
		return notify.DefaultConfig(), nil
	}
	if err != nil {
		return notify.Config{}, err
	}
	if !row.Encrypted {
		return notify.Config{}, errors.New("禁止加载未加密的通知配置")
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(row.Value)
	if err != nil {
		return notify.Config{}, err
	}
	plain, err := config.Decrypt(s.cfg.SecretKey, cipherBytes)
	if err != nil {
		return notify.Config{}, err
	}
	defer clear(plain)
	var cfg notify.Config
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return notify.Config{}, err
	}
	return cfg.Normalize(), nil
}

func (s *Server) saveNotifyConfig(ctx context.Context, cfg notify.Config) error {
	norm := cfg.Normalize()
	if err := norm.Validate(); err != nil {
		return err
	}
	plain, err := json.Marshal(norm)
	if err != nil {
		return err
	}
	defer clear(plain)
	enc, err := config.Encrypt(s.cfg.SecretKey, plain)
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(enc)
	return s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: notifySettingKey, Encrypted: true, Value: encoded})
	})
}

func (s *Server) getNotifications(w http.ResponseWriter, r *http.Request) {
	respond(w, s.notifier.Config().PublicView(), nil)
}

type notifyUpdateRequest struct {
	Config      notify.Config `json:"config"`
	KeepSecrets bool          `json:"keep_secrets"`
}

func (s *Server) putNotifications(w http.ResponseWriter, r *http.Request) {
	var req notifyUpdateRequest
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	merged := req.Config.MergeSecrets(s.notifier.Config(), req.KeepSecrets)
	if err := s.saveNotifyConfig(r.Context(), merged); err != nil {
		fail(w, 400, err)
		return
	}
	s.notifier.UpdateConfig(merged)
	respond(w, merged.PublicView(), nil)
}

func (s *Server) testNotifications(w http.ResponseWriter, r *http.Request) {
	var req notifyUpdateRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	} else {
		req.Config = s.notifier.Config()
		req.KeepSecrets = true
	}
	candidate := req.Config.MergeSecrets(s.notifier.Config(), req.KeepSecrets)
	if err := s.notifier.SendTest(r.Context(), candidate); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true}, nil)
}
