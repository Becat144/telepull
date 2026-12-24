package proxy

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// 加密持久化配置项 Key（对应设计文档 7.2）。
const (
	SettingKeyProxyURL = "proxy_url"
	SettingKeyProfile  = "proxy_profile_v1"
	SettingKeyCatalog  = "proxy_catalog_v1"

	// BuiltinProxyMarker 写入旧版 proxy_url 字段，防止未切换模式的旧版服务降级后意外直连。
	BuiltinProxyMarker = "builtin://managed-by-proxy-profile-v1"
)

// StoredState 是一次性读取的持久化代理状态。
type StoredState struct {
	Profile  Profile
	Catalog  Catalog
	Migrated bool // 若从旧版 proxy_url 推导得出（尚无 proxy_profile_v1）则为 true
}

func encryptJSON(key []byte, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	defer clear(plain)
	return encryptString(key, string(plain))
}

func encryptString(key []byte, s string) (string, error) {
	b := []byte(s)
	defer clear(b)
	enc, err := config.Encrypt(key, b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

func decryptSetting(key []byte, row store.Setting) ([]byte, error) {
	if !row.Encrypted {
		return nil, newPermanentError(CodeConfigCorrupted, "禁止加载未加密的代理配置")
	}
	raw, err := base64.StdEncoding.DecodeString(row.Value)
	if err != nil {
		return nil, wrapPermanentError(CodeConfigCorrupted, "代理配置编码损坏", err)
	}
	plain, err := config.Decrypt(key, raw)
	if err != nil {
		return nil, wrapPermanentError(CodeDecryptFailed, "代理配置解密失败", err)
	}
	return plain, nil
}

// LoadState 读取代理配置并兼容旧版 proxy_url 迁移。
// 新版配置损坏或解密失败时直接返回错误，禁止静默回退直连。
func LoadState(db *store.Store, key []byte) (StoredState, error) {
	if db == nil {
		return StoredState{}, newPermanentError(CodeConfigCorrupted, "存储未初始化")
	}
	profileRow, pErr := db.Setting(SettingKeyProfile)
	if pErr != nil && !errors.Is(pErr, sql.ErrNoRows) {
		return StoredState{}, pErr
	}
	hasProfile := pErr == nil

	catalogRow, cErr := db.Setting(SettingKeyCatalog)
	if cErr != nil && !errors.Is(cErr, sql.ErrNoRows) {
		return StoredState{}, cErr
	}
	hasCatalog := cErr == nil

	if hasProfile {
		plain, err := decryptSetting(key, profileRow)
		if err != nil {
			return StoredState{}, err
		}
		defer clear(plain)

		var profile Profile
		if err := json.Unmarshal(plain, &profile); err != nil {
			return StoredState{}, wrapPermanentError(CodeConfigCorrupted, "代理 Profile JSON 解析失败", err)
		}
		if profile.SchemaVersion != CurrentSchemaVersion {
			return StoredState{}, newPermanentError(CodeConfigCorrupted, "不支持的代理 Profile 版本")
		}
		if !profile.Mode.Valid() {
			return StoredState{}, newPermanentError(CodeConfigCorrupted, "代理 Profile 模式无效")
		}
		if profile.Core == "" {
			profile.Core = DefaultCoreName
		}

		catalog := DefaultCatalog()
		if hasCatalog {
			catPlain, err := decryptSetting(key, catalogRow)
			if err != nil {
				return StoredState{}, err
			}
			defer clear(catPlain)
			if err := json.Unmarshal(catPlain, &catalog); err != nil {
				return StoredState{}, wrapPermanentError(CodeConfigCorrupted, "代理目录 JSON 解析失败", err)
			}
			if catalog.SchemaVersion != CurrentSchemaVersion {
				return StoredState{}, newPermanentError(CodeConfigCorrupted, "不支持的代理目录版本")
			}
			if catalog.Nodes == nil {
				catalog.Nodes = []Node{}
			}
			if catalog.Subscriptions == nil {
				catalog.Subscriptions = []Subscription{}
			}
		}

		if err := ValidateProfile(profile, catalog); err != nil {
			return StoredState{}, wrapPermanentError(CodeConfigCorrupted, err.Error(), err)
		}
		return StoredState{Profile: profile, Catalog: catalog}, nil
	}

	// 没有 proxy_profile_v1 时，检查旧版 proxy_url。
	legacyRow, lErr := db.Setting(SettingKeyProxyURL)
	if errors.Is(lErr, sql.ErrNoRows) {
		return StoredState{
			Profile:  DefaultProfile(),
			Catalog:  DefaultCatalog(),
			Migrated: true,
		}, nil
	}
	if lErr != nil {
		return StoredState{}, lErr
	}
	plain, err := decryptSetting(key, legacyRow)
	if err != nil {
		return StoredState{}, err
	}
	defer clear(plain)
	rawURL := strings.TrimSpace(string(plain))
	if rawURL == BuiltinProxyMarker {
		return StoredState{}, newPermanentError(CodeConfigCorrupted, "检测到内置代理降级标记，但缺少 Profile 配置，已禁止自动直连")
	}
	if rawURL == "" {
		return StoredState{
			Profile:  DefaultProfile(),
			Catalog:  DefaultCatalog(),
			Migrated: true,
		}, nil
	}
	if err := ValidateExternalProxyURL(rawURL); err != nil {
		return StoredState{}, wrapPermanentError(CodeConfigCorrupted, "旧版代理地址无效，已禁止自动直连", err)
	}
	p := DefaultProfile()
	p.Mode = ModeExternal
	p.ExternalURL = rawURL
	return StoredState{
		Profile:  p,
		Catalog:  DefaultCatalog(),
		Migrated: true,
	}, nil
}

// SaveState 在单个数据库事务中原子保存 Profile、Catalog 与同步后的旧版 proxy_url。
// direct/external 同步写入实际值；builtin 写入 BuiltinProxyMarker，防止降级后意外直连。
func SaveState(ctx context.Context, db *store.Store, key []byte, profile Profile, catalog Catalog) error {
	if db == nil {
		return newPermanentError(CodeConfigCorrupted, "存储未初始化")
	}
	profile.SchemaVersion = CurrentSchemaVersion
	if profile.Core == "" {
		profile.Core = DefaultCoreName
	}
	catalog.SchemaVersion = CurrentSchemaVersion
	if catalog.Nodes == nil {
		catalog.Nodes = []Node{}
	}
	if catalog.Subscriptions == nil {
		catalog.Subscriptions = []Subscription{}
	}
	if err := ValidateProfile(profile, catalog); err != nil {
		return err
	}
	if len(catalog.Nodes) > MaxTotalNodes {
		return newError(CodeTooManyNodes, "节点总数超出限制")
	}
	if len(catalog.Subscriptions) > MaxSubscriptions {
		return newError(CodeTooManySubs, "订阅总数超出限制")
	}

	encProfile, err := encryptJSON(key, profile)
	if err != nil {
		return err
	}
	encCatalog, err := encryptJSON(key, catalog)
	if err != nil {
		return err
	}

	legacyVal := ""
	switch profile.Mode {
	case ModeDirect:
		legacyVal = ""
	case ModeExternal:
		legacyVal = profile.ExternalURL
	case ModeBuiltin:
		legacyVal = BuiltinProxyMarker
	}
	encLegacy, err := encryptString(key, legacyVal)
	if err != nil {
		return err
	}

	return db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.SaveSetting(store.Setting{Key: SettingKeyProfile, Encrypted: true, Value: encProfile}); err != nil {
			return err
		}
		if err := tx.SaveSetting(store.Setting{Key: SettingKeyCatalog, Encrypted: true, Value: encCatalog}); err != nil {
			return err
		}
		return tx.SaveSetting(store.Setting{Key: SettingKeyProxyURL, Encrypted: true, Value: encLegacy})
	})
}

// ApplyLegacyProxyUpdate 将旧版 API 的 proxy_url + keep_auth 请求映射到新 Profile。
// 仅允许同一主机（忽略大小写）修改端口时保留已有外部代理凭据；更换主机禁止继承凭据。
func ApplyLegacyProxyUpdate(current Profile, rawURL string, keepAuth bool) (Profile, error) {
	next := current
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		next.Mode = ModeDirect
		next.ExternalURL = ""
		next.Revision++
		return next, nil
	}
	if err := ValidateExternalProxyURL(rawURL); err != nil {
		return Profile{}, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return Profile{}, newError(CodeInvalidURI, "外部代理地址无效")
	}
	if u.User == nil && keepAuth && current.ExternalURL != "" {
		oldURL, err := url.Parse(current.ExternalURL)
		if err == nil && oldURL.User != nil {
			if !strings.EqualFold(oldURL.Hostname(), u.Hostname()) {
				return Profile{}, newError(CodeConflictingParam, "更换代理主机时不能自动保留旧认证信息，请重新填写")
			}
			u.User = oldURL.User
		}
	}
	next.Mode = ModeExternal
	next.ExternalURL = u.String()
	next.Revision++
	return next, nil
}
