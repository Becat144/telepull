package server

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	roots := s.cfg.AllowedRoots
	parent := ""
	items := []M{}
	seen := map[string]bool{}
	accessibleSet := map[string]bool{}
	for _, root := range s.cfg.AccessibleRoots {
		if real, err := config.ValidateAllowedPath(root, roots); err == nil {
			accessibleSet[real] = true
		}
	}
	add := func(path string, isRoot bool) {
		real, err := config.ValidateAllowedPath(path, roots)
		if err != nil || seen[real] {
			return
		}
		if info, e := os.Stat(real); e == nil && info.IsDir() {
			seen[real] = true
			item := M{"path": real, "name": filepath.Base(path)}
			if isRoot {
				item["authorized"] = accessibleSet[real]
				item["writable"] = config.ProbeWritable(real, roots) == nil
			}
			items = append(items, item)
		}
	}
	if path == "" {
		// 优先展示用户在系统「文件夹权限」中显式授权的目录，再展示应用默认共享目录。
		for _, root := range s.cfg.AccessibleRoots {
			add(root, true)
		}
		for _, root := range roots {
			add(root, true)
		}
	} else {
		var err error
		path, err = config.ValidateAllowedPath(path, roots)
		if err != nil {
			fail(w, 400, err)
			return
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			fail(w, 400, err)
			return
		}
		if up := filepath.Dir(path); up != path {
			parent, _ = config.ValidateAllowedPath(up, roots)
		}
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				add(filepath.Join(path, entry.Name()), false)
			}
		}
	}
	respond(w, M{"path": path, "parent": parent, "items": items, "total": len(items)}, nil)
}

func (s *Server) probe(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Path string `json:"path"`
	}
	if err := decode(r, &data); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"writable": true}, config.ProbeWritable(data.Path, s.cfg.AllowedRoots))
}
