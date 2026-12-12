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
	add := func(path string) {
		real, err := config.ValidateAllowedPath(path, roots)
		if err != nil {
			return
		}
		if info, e := os.Stat(real); e == nil && info.IsDir() {
			items = append(items, M{"path": real, "name": filepath.Base(path)})
		}
	}
	if path == "" {
		for _, root := range roots {
			add(root)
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
				add(filepath.Join(path, entry.Name()))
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
