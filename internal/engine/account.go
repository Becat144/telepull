package engine

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

var ErrOffline = errors.New("Telegram 会话未登录")
var ErrAccountMismatch = errors.New("Telegram 账号与绑定不一致")

// NewBoundSessions 在首次登录后建立绑定，换号不会覆盖原账号。登录变更后重新建立会话组。
func NewBoundSessions(ctx context.Context, api TelegramEngine, dual bool, db *store.Store) (*Sessions, error) {
	s, probe := NewSessions(ctx, api, dual)
	if probe != nil && !errors.Is(probe, ErrOffline) && !errors.Is(probe, ErrAccountMismatch) {
		return nil, probe
	}
	e := db.Write(ctx, func(tx *store.Tx) error {
		const key = "bound_telegram_user_id"
		prev, e := tx.Setting(key)
		if errors.Is(e, sql.ErrNoRows) {
			if probe != nil {
				return nil
			}
			return tx.SaveSetting(store.Setting{Key: key, Value: strconv.FormatInt(s.userID, 10)})
		}
		if e != nil {
			return e
		}
		id, e := strconv.ParseInt(prev.Value, 10, 64)
		if e != nil {
			return e
		}
		if probe == nil && id == s.userID {
			return nil
		}
		if probe == nil {
			probe = ErrAccountMismatch
		}
		reason := "account_mismatch"
		if errors.Is(probe, ErrOffline) {
			reason = "auth_expired"
		}
		return tx.PauseAccount(id, reason)
	})
	if e != nil || probe != nil {
		return nil, errors.Join(e, probe)
	}
	return s, nil
}
