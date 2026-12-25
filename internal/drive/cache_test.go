package drive

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestLoadLegacyCache(t *testing.T) {
	db, e := store.Open(filepath.Join(t.TempDir(), "drive.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	svc := Service{DB: db, Key: make([]byte, 32)}
	b, e := config.Encrypt(svc.Key, []byte(`{"Folder":"existing","Refresh":"tok","ClientID":"cid","Sources":[7]}`))
	if e != nil {
		t.Fatal(e)
	}
	e = db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: setting, Encrypted: true, Value: base64.StdEncoding.EncodeToString(b)})
	})
	if e != nil {
		t.Fatal(e)
	}
	cfg, e := svc.Load()
	if e != nil || len(cfg.Accounts) != 1 {
		t.Fatalf("旧配置迁移失败 %v %+v", e, cfg)
	}
	acc := cfg.Accounts[0]
	if acc.ID != "legacy-google" || acc.Provider != ProviderGoogle || acc.Folder != "existing" || acc.Refresh != "tok" || acc.ClientID != "cid" || len(acc.Sources) != 1 || acc.Sources[0] != 7 || cfg.Cache.Mode != "disk" || cfg.Cache.Bytes() != 256<<20 {
		t.Fatalf("迁移字段不符 %+v", cfg)
	}
}
