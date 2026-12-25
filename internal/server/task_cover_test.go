package server

import (
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestCoverAccess(t *testing.T) {
	dir := t.TempDir()
	a := store.Task{FinalPath: filepath.Join(dir, "film.mp4")}
	p := filepath.Join(dir, "film-poster.jpg")
	for _, v := range []struct {
		root    string
		content string
		ok      bool
	}{{dir, "hello", false}, {t.TempDir(), "\xff\xd8\xff", false}, {dir, "\xff\xd8\xff", true}} {
		if err := os.WriteFile(p, []byte(v.content), 0600); err != nil {
			t.Fatal(err)
		}
		f, _, _, ok := openTaskCoverFile(a, store.Source{}, []string{v.root})
		if f != nil {
			f.Close()
		}
		if ok != v.ok {
			t.Fatal("封面权限或格式检查错误")
		}
	}
}
