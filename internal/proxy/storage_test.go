package proxy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func openTestStore(t *testing.T) (*store.Store, []byte) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand key: %v", err)
	}
	return db, key
}

func saveRawEncrypted(t *testing.T, db *store.Store, key []byte, k, v string) {
	t.Helper()
	enc, err := config.Encrypt(key, []byte(v))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: k, Encrypted: true, Value: base64.StdEncoding.EncodeToString(enc)})
	}); err != nil {
		t.Fatalf("save setting: %v", err)
	}
}

func TestStorageMigrationAndSafety(t *testing.T) {
	t.Run("Empty DB defaults to direct", func(t *testing.T) {
		db, key := openTestStore(t)
		st, err := LoadState(db, key)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Profile.Mode != ModeDirect || !st.Migrated {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("Empty legacy proxy_url maps to direct", func(t *testing.T) {
		db, key := openTestStore(t)
		saveRawEncrypted(t, db, key, SettingKeyProxyURL, "")
		st, err := LoadState(db, key)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Profile.Mode != ModeDirect || !st.Migrated {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("Valid legacy proxy_url migrates to external", func(t *testing.T) {
		db, key := openTestStore(t)
		saveRawEncrypted(t, db, key, SettingKeyProxyURL, "socks5://user:pass@127.0.0.1:7890")
		st, err := LoadState(db, key)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if st.Profile.Mode != ModeExternal || st.Profile.ExternalURL != "socks5://user:pass@127.0.0.1:7890" || !st.Migrated {
			t.Fatalf("unexpected state: %+v", st)
		}
	})

	t.Run("Builtin downgrade marker without profile fails closed", func(t *testing.T) {
		db, key := openTestStore(t)
		saveRawEncrypted(t, db, key, SettingKeyProxyURL, BuiltinProxyMarker)
		if _, err := LoadState(db, key); ErrorCode(err) != CodeConfigCorrupted {
			t.Fatalf("expected CONFIG_CORRUPTED, got %v", err)
		}
	})

	t.Run("Unencrypted profile rejected", func(t *testing.T) {
		db, key := openTestStore(t)
		if err := db.Write(context.Background(), func(tx *store.Tx) error {
			return tx.SaveSetting(store.Setting{Key: SettingKeyProfile, Encrypted: false, Value: "{}"})
		}); err != nil {
			t.Fatalf("save: %v", err)
		}
		if _, err := LoadState(db, key); ErrorCode(err) != CodeConfigCorrupted {
			t.Fatalf("expected CONFIG_CORRUPTED, got %v", err)
		}
	})

	t.Run("Wrong key fails closed without falling back to direct", func(t *testing.T) {
		db, key := openTestStore(t)
		node, _ := ParseNode("trojan://secret@example.com:443#N1")
		profile := Profile{Mode: ModeBuiltin, ActiveNodeID: node.ID, ExternalURL: "socks5://127.0.0.1:7890", Revision: 2}
		catalog := Catalog{Nodes: []Node{node}}
		if err := SaveState(context.Background(), db, key, profile, catalog); err != nil {
			t.Fatalf("save state: %v", err)
		}
		// 确认旧版 proxy_url 被写入 BuiltinProxyMarker
		row, err := db.Setting(SettingKeyProxyURL)
		if err != nil {
			t.Fatalf("read legacy key: %v", err)
		}
		plain, err := decryptSetting(key, row)
		if err != nil || string(plain) != BuiltinProxyMarker {
			t.Fatalf("expected downgrade marker, got %q err=%v", string(plain), err)
		}

		// 错误密钥读取必须报错
		wrongKey := make([]byte, 32)
		if _, err := LoadState(db, wrongKey); ErrorCode(err) != CodeDecryptFailed {
			t.Fatalf("expected DECRYPT_FAILED, got %v", err)
		}

		// 正确密钥往返无损
		loaded, err := LoadState(db, key)
		if err != nil {
			t.Fatalf("load state: %v", err)
		}
		if loaded.Migrated || loaded.Profile.Mode != ModeBuiltin || loaded.Profile.ActiveNodeID != node.ID || loaded.Profile.ExternalURL != "socks5://127.0.0.1:7890" {
			t.Fatalf("unexpected loaded state: %+v", loaded)
		}
		if len(loaded.Catalog.Nodes) != 1 || loaded.Catalog.Nodes[0].Auth.Password != "secret" {
			t.Fatalf("unexpected catalog nodes: %+v", loaded.Catalog.Nodes)
		}
	})
}

func TestApplyLegacyProxyUpdate(t *testing.T) {
	cur := Profile{Mode: ModeExternal, ExternalURL: "socks5://alice:s3cr3t@127.0.0.1:7890", Revision: 1}

	// 同主机改端口 + keep_auth 保留凭据
	updated, err := ApplyLegacyProxyUpdate(cur, "socks5://127.0.0.1:1080", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if updated.ExternalURL != "socks5://alice:s3cr3t@127.0.0.1:1080" || updated.Revision != 2 {
		t.Fatalf("unexpected updated profile: %+v", updated)
	}

	// 更换主机 + keep_auth 必须拒绝自动继承旧凭据
	if _, err := ApplyLegacyProxyUpdate(cur, "socks5://192.168.1.50:7890", true); ErrorCode(err) != CodeConflictingParam {
		t.Fatalf("expected CONFLICTING_PARAM on cross-host auth inheritance, got %v", err)
	}

	// 空 URL 自动切回 direct
	direct, err := ApplyLegacyProxyUpdate(cur, "", false)
	if err != nil || direct.Mode != ModeDirect || direct.ExternalURL != "" {
		t.Fatalf("unexpected direct profile: %+v err=%v", direct, err)
	}
}
