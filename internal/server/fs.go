package server

import (
	"errors"
	"github.com/google/uuid"
	"net/http"
	"os"
	"path/filepath"
	"sort"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

func (s *Server) browse(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	roots := s.allowedRoots()
	accessibleRoots := s.accessibleRoots()
	path := rawPath
	parent := ""
	items := []M{}
	seen := map[string]bool{}
	accessibleSet := map[string]bool{}
	for _, root := range accessibleRoots {
		if d, err := s.openAllowedDir(root, roots); err == nil {
			if real, err := config.ValidateAllowedPath(root, roots); err == nil {
				accessibleSet[real] = true
			}
			d.Close()
		}
	}
	add := func(p string, isRoot bool) {
		real, err := config.ValidateAllowedPath(p, roots)
		if err != nil || seen[real] {
			return
		}
		// 通过句柄打开并 Stat，绝不按路径二次 os.Stat 访问动态授权目录。
		dir, err := s.openAllowedDir(p, roots)
		if err != nil {
			return
		}
		defer dir.Close()
		info, e := dir.Stat()
		if e != nil || !info.IsDir() {
			return
		}
		seen[real] = true
		item := M{"path": real, "name": filepath.Base(p)}
		if isRoot {
			item["authorized"] = accessibleSet[real]
			item["writable"] = s.probeWritable(real, roots) == nil
		}
		items = append(items, item)
	}
	if rawPath == "" {
		// 优先展示用户在系统「文件夹权限」中显式授权的目录，再展示应用默认共享目录。
		for _, root := range accessibleRoots {
			add(root, true)
		}
		for _, root := range roots {
			add(root, true)
		}
	} else {
		var err error
		path, err = config.ValidateAllowedPath(rawPath, roots)
		if err != nil {
			fail(w, 400, err)
			return
		}
		dir, err := s.openAllowedDir(path, roots)
		if err != nil {
			fail(w, 400, err)
			return
		}
		defer dir.Close()
		entries, err := dir.ReadDir(-1)
		if err != nil {
			fail(w, 400, err)
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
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
	respond(w, M{"writable": true}, s.probeWritable(data.Path, s.allowedRoots()))
}

// 动态授权只允许从身份相符的根句柄逐级打开。旧请求携带的路径不能恢复已撤销的授权。
func (s *Server) openAllowedDir(path string, roots []string) (*os.File, error) {
	real, err := config.ValidateAllowedPath(path, roots)
	if err != nil {
		return nil, err
	}
	snap := s.roots.Load()
	if snap != nil {
		// 匹配动态授权状态表中的根：一律走 openGrant 句柄身份核验，绝不回退到按路径打开同名新目录。
		for _, g := range snap.DynamicStates {
			if _, ok := localRel(g.Path, real); ok {
				f, err := s.openUnderRoot(real, []string{g.Path}, 0, false)
				if err != nil {
					return nil, err
				}
				if s.roots.Load() != snap {
					f.Close()
					return nil, errors.New("授权已变更，请重试")
				}
				return f, nil
			}
		}
		// 若 real 落在旧 roots 快照的已撤销动态根下，但快照里找不到匹配身份，禁止当作静态路径打开。
		for _, dyn := range snap.Dynamic {
			if _, ok := localRel(dyn, real); ok {
				if _, okStatic := localRelInSlice(real, s.staticAllowedOnly(snap)); !okStatic {
					return nil, errors.New("动态授权目录已失效或身份不匹配")
				}
			}
		}
	}
	return s.openUnderRoot(real, roots, 0, false)
}

func (s *Server) staticAllowedOnly(snap *rootsSnapshot) []string {
	var static []string
	for _, root := range snap.Allowed {
		if !containsOSPath(snap.Dynamic, root) {
			static = append(static, root)
		}
	}
	return static
}

func localRelInSlice(target string, roots []string) (string, bool) {
	for _, r := range roots {
		if rel, ok := localRel(r, target); ok {
			return rel, true
		}
	}
	return "", false
}

func (s *Server) probeWritable(path string, roots []string) error {
	// 只要路径位于动态授权根之下（即便服务端以非桌面模式运行或继承自桌面主账号），也必须走句柄写入探测。
	snap := s.roots.Load()
	underDynamic := false
	if snap != nil {
		for _, g := range snap.DynamicStates {
			if _, ok := localRel(g.Path, filepath.Clean(path)); ok {
				underDynamic = true
				break
			}
		}
	}
	if !s.cfg.IsDesktop() && !underDynamic {
		return config.ProbeWritable(path, roots)
	}
	dir, err := s.openAllowedDir(path, roots)
	if err != nil {
		return err
	}
	defer dir.Close()
	return probeHandle(dir, ".tg-fnos-dl-probe-"+uuid.NewString())
}
