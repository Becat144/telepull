package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func cliEnv(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"TLS_CERT_FILE", "TLS_KEY_FILE", "TLS_AUTO_SELF_SIGNED", "TRIM_SERVICE_PORT", "TRIM_DATA_SHARE_PATHS", "MOCK_VIDEO_PATH", "VERIFY_TDL_PROXY"} {
		t.Setenv(name, "")
	}
	root := t.TempDir()
	t.Setenv("TRIM_PKGVAR", root)
	t.Setenv("APP_ENV", "production")
	t.Setenv("ENGINE_MODE", "mock")
	t.Setenv("TDL_BIN", filepath.Join(root, "no-tdl"))
	return root
}

func TestRotateAndRedact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	w, err := openLog(path, 125)
	if err != nil {
		t.Fatal(err)
	}
	log := newLogger(w)
	for i := range 9 {
		log.Info(fmt.Sprint("记录", i), slog.String("password", "SENSITIVE"))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		name := path
		if i > 0 {
			name += fmt.Sprint(".", i)
		}
		b, err := os.ReadFile(name)
		if err != nil || bytes.Contains(b, []byte("SENSITIVE")) || !bytes.Contains(b, []byte(fmt.Sprint("记录", 8-i))) {
			t.Fatal(name, string(b), err)
		}
	}
	if _, err := os.Stat(path + ".6"); !os.IsNotExist(err) {
		t.Fatal("轮转超出保留份数")
	}
}
