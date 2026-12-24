package server

import (
	"bytes"
	"embed"
	"html"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
)

//go:embed all:webdist
var assets embed.FS

func (s *Server) spa(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" || path.Ext(name) == "" {
		name = "index.html"
	}
	if !fs.ValidPath(name) || strings.HasPrefix(name, ".") {
		http.NotFound(w, r)
		return
	}
	b, e := assets.ReadFile("webdist/" + name)
	if e != nil {
		if name == "index.html" {
			http.Error(w, "请先在 web 目录构建管理台，再编译服务", 503)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if name == "index.html" {
		base := "/"
		if s.cfg.GatewayPrefix != "" && (auth.IsGateway(r.Context()) || hasMountedPrefix(r.Context())) {
			base = s.cfg.GatewayPrefix + "/"
		}
		b = bytes.Replace(b, []byte("<head>"), []byte(`<head><base href="`+html.EscapeString(base)+`">`), 1)
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	}
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}
