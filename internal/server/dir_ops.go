package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

// openUnderRoot 从匹配路径的授权根句柄出发逐级相对打开 real 目录。
// 动态授权根使用 openGrant 在句柄上核对身份；静态根打开后逐级使用 O_NOFOLLOW / 拒绝重解析点。
func (s *Server) openUnderRoot(real string, roots []string, perm os.FileMode, create bool) (*os.File, error) {
	snap := s.roots.Load()
	allowed := roots
	if allowed == nil {
		if snap != nil {
			allowed, _, _ = s.filterSnapshotRoots(snap)
		} else {
			allowed = slicesCloneStrings(s.cfg.AllowedRoots)
		}
	}
	// 优先选择最具体的授权根，减少逐级遍历步数。
	ordered := append([]string(nil), allowed...)
	for i := 0; i < len(ordered); i++ {
		for j := i + 1; j < len(ordered); j++ {
			if len(ordered[j]) > len(ordered[i]) {
				ordered[i], ordered[j] = ordered[j], ordered[i]
			}
		}
	}

	type candidate struct {
		root  string
		grant *rootGrant
	}
	var cands []candidate
	if snap != nil {
		// 先匹配动态授权（含身份信息），一旦路径落在动态根下就绝不回退到按路径静态打开。
		for _, g := range snap.DynamicStates {
			if _, ok := localRel(g.Path, real); ok {
				gCopy := g
				cands = append(cands, candidate{root: g.Path, grant: &gCopy})
			}
		}
	}
	if len(cands) == 0 {
		for _, root := range ordered {
			if _, ok := localRel(root, real); ok {
				// 禁止把当前快照中已知但身份已失效的动态根当作普通静态路径打开。
				if snap != nil && containsOSPath(snap.Dynamic, root) {
					if _, okInStates := findGrant(snap.DynamicStates, root); !okInStates {
						return nil, errors.New("动态授权目录身份已失效")
					}
				}
				cands = append(cands, candidate{root: root})
			}
		}
	}
	if len(cands) == 0 {
		return nil, errors.New("路径不在已授权的共享目录中")
	}

	var lastErr error
	for _, c := range cands {
		rel, _ := localRel(c.root, real)
		f, err := s.openChainRoot(c.root, c.grant)
		if err != nil {
			lastErr = err
			continue
		}
		opened, err := walkRelative(f, rel, perm, create)
		if create && err == nil {
			// 逐级创建过程中若根授权快照被撤销/更新，立即拒绝返回已打开的句柄。
			if cur := s.roots.Load(); cur != snap {
				opened.Close()
				return nil, errors.New("授权已变更，请重试")
			}
		}
		if err != nil {
			lastErr = err
		}
		if err == nil {
			return opened, nil
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("无法打开授权目录")
}

func (s *Server) openChainRoot(root string, grant *rootGrant) (*os.File, error) {
	if grant != nil {
		return openGrant(*grant)
	}
	f, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.IsDir() {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("授权根不是目录")
	}
	return f, nil
}

func walkRelative(root *os.File, rel string, perm os.FileMode, create bool) (*os.File, error) {
	cur := root
	if rel == "." || rel == "" {
		return cur, nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		var next *os.File
		var err error
		if create {
			next, err = mkdirRelative(cur, part, perm)
		} else {
			next, err = openRelative(cur, part, false)
		}
		if err != nil {
			cur.Close()
			return nil, err
		}
		cur.Close()
		cur = next
	}
	return cur, nil
}

func localRel(root, target string) (string, bool) {
	cr := filepath.Clean(strings.TrimSpace(root))
	ct := filepath.Clean(strings.TrimSpace(target))
	if cr == "" || ct == "" {
		return "", false
	}
	rel, err := filepath.Rel(cr, ct)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return rel, true
}

func slicesCloneStrings(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// mkdirAllAllowed 在已验证的授权根句柄下逐级创建目录，绝不按字符串路径二次打开。
func (s *Server) mkdirAllAllowed(path string, perm os.FileMode) (string, error) {
	roots := s.allowedRoots()
	real, err := config.ValidateAllowedPath(path, roots)
	if err != nil {
		return "", err
	}
	f, err := s.openUnderRoot(real, roots, perm, true)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.IsDir() {
		if err != nil {
			return "", err
		}
		return "", errors.New("目标路径不是目录")
	}
	return real, nil
}

// openExistingAncestor 在句柄链上打开 real 或其最近已存在的祖先目录，返回目标的真实规范路径。
func (s *Server) openExistingAncestor(real string, roots []string) (*os.File, error) {
	probe := real
	for {
		f, err := s.openUnderRoot(probe, roots, 0, false)
		if err == nil {
			return f, nil
		}
		if !isMissingOpenErr(err) {
			return nil, err
		}
		// 确保在回退父目录时仍在授权根范围内
		rel := ""
		for _, r := range roots {
			if sub, ok := localRel(r, probe); ok {
				rel = sub
				break
			}
		}
		parent := filepath.Dir(probe)
		if rel == "." || rel == "" || parent == probe {
			return nil, err
		}
		probe = parent
	}
}

func findGrant(grants []rootGrant, root string) (rootGrant, bool) {
	for _, g := range grants {
		if sameOSPath(g.Path, root) {
			return g, true
		}
	}
	return rootGrant{}, false
}
