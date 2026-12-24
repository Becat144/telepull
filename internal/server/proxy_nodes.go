package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
)

type proxyNodeView struct {
	proxy.NodeSummary
	Active bool `json:"active"`
}

func (s *Server) listProxyNodes(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	prof := s.proxyProf
	cat := s.proxyCat
	s.mu.RUnlock()

	items := make([]proxyNodeView, 0, len(cat.Nodes))
	for _, n := range cat.Nodes {
		items = append(items, proxyNodeView{
			NodeSummary: n.Summary(),
			Active:      n.ID == prof.ActiveNodeID,
		})
	}
	respond(w, M{
		"items":          items,
		"total":          len(items),
		"active_node_id": prof.ActiveNodeID,
		"revision":       prof.Revision,
	}, nil)
}

type importNodesRequest struct {
	Format   proxy.ImportFormat `json:"format"`
	Content  string             `json:"content"`
	Revision *uint64            `json:"revision"`
}

func sameProxyNode(a, b proxy.Node) bool {
	return a.Protocol == b.Protocol &&
		strings.EqualFold(a.Server, b.Server) &&
		a.Port == b.Port &&
		a.Auth.UUID == b.Auth.UUID &&
		a.Auth.Username == b.Auth.Username &&
		a.Auth.Password == b.Auth.Password &&
		strings.EqualFold(a.Transport.Type, b.Transport.Type) &&
		a.Transport.Path == b.Transport.Path &&
		strings.EqualFold(a.Transport.Host, b.Transport.Host) &&
		a.Transport.ServiceName == b.Transport.ServiceName &&
		a.TLS.Enabled == b.TLS.Enabled &&
		strings.EqualFold(a.TLS.ServerName, b.TLS.ServerName) &&
		a.TLS.RealityKey == b.TLS.RealityKey &&
		a.Cipher == b.Cipher &&
		a.Flow == b.Flow
}

func (s *Server) importProxyNodes(w http.ResponseWriter, r *http.Request) {
	var req importNodesRequest
	if err := decodeLimit(r, &req, proxy.MaxImportBytes+(64<<10)); err != nil {
		failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, err.Error())
		return
	}
	res, err := proxy.ParseImport([]byte(req.Content), req.Format)
	if err != nil {
		failProxyError(w, err)
		return
	}

	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()

	if req.Revision != nil && *req.Revision != curProf.Revision {
		failCode(w, http.StatusConflict, codeRevisionConflict, "代理配置已被其他操作更新，请刷新后重试")
		return
	}

	nextCat := curCat
	nextCat.Nodes = append([]proxy.Node(nil), curCat.Nodes...)

	var imported []proxy.NodeSummary
	duplicates := 0
	issues := make([]proxy.ImportIssue, 0, len(res.Rejected)+len(res.Warnings))
	issues = append(issues, res.Rejected...)
	for _, wItem := range res.Warnings {
		if wItem.Code == proxy.CodeDuplicateNode {
			duplicates++
		}
		issues = append(issues, wItem)
	}

	for _, n := range res.Nodes {
		dup := false
		for _, existing := range nextCat.Nodes {
			if sameProxyNode(existing, n) {
				dup = true
				break
			}
		}
		if dup {
			duplicates++
			issues = append(issues, proxy.ImportIssue{
				Code:    proxy.CodeDuplicateNode,
				Message: "检测到已存在的重复节点，已跳过",
			})
			continue
		}
		if len(nextCat.Nodes) >= proxy.MaxTotalNodes {
			issues = append(issues, proxy.ImportIssue{
				Code:    proxy.CodeTooManyNodes,
				Message: "节点总数超出上限",
			})
			continue
		}
		nextCat.Nodes = append(nextCat.Nodes, n)
		imported = append(imported, n.Summary())
	}

	nextProf := curProf
	if len(imported) > 0 {
		nextProf.Revision++
		if err := proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, nextProf, nextCat); err != nil {
			failProxyError(w, err)
			return
		}
		s.mu.Lock()
		s.proxyProf = nextProf
		s.proxyCat = nextCat
		s.mu.Unlock()
		if s.proxyMgr != nil {
			s.proxyMgr.UpdateCatalog(nextCat)
		}
	}

	if imported == nil {
		imported = []proxy.NodeSummary{}
	}
	respond(w, M{
		"imported":   len(imported),
		"duplicates": duplicates,
		"rejected":   len(res.Rejected),
		"issues":     issues,
		"nodes":      imported,
		"revision":   nextProf.Revision,
	}, nil)
}

type selectNodeRequest struct {
	Activate bool    `json:"activate"`
	Revision *uint64 `json:"revision"`
}

func (s *Server) selectProxyNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req selectNodeRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			failCode(w, http.StatusBadRequest, proxy.CodeInvalidInput, err.Error())
			return
		}
	}

	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()

	if req.Revision != nil && *req.Revision != curProf.Revision {
		failCode(w, http.StatusConflict, codeRevisionConflict, "代理配置已被其他操作更新，请刷新后重试")
		return
	}
	if _, ok := curCat.FindNode(id); !ok {
		failProxyError(w, proxy.ErrNodeNotFound)
		return
	}

	nextProf := curProf
	nextProf.ActiveNodeID = id
	if req.Activate {
		nextProf.Mode = proxy.ModeBuiltin
	}
	nextProf.Revision++

	persist := func(p proxy.Profile, c proxy.Catalog) error {
		return proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, p, c)
	}
	if s.proxyMgr != nil {
		if err := s.proxyMgr.Apply(r.Context(), nextProf, curCat, persist); err != nil {
			failProxyError(w, err)
			return
		}
	} else {
		if err := persist(nextProf, curCat); err != nil {
			failProxyError(w, err)
			return
		}
	}

	s.mu.Lock()
	s.proxyProf = nextProf
	if nextProf.Mode == proxy.ModeBuiltin {
		_ = s.setProxy("")
	}
	s.mu.Unlock()

	if nextProf.Mode == proxy.ModeBuiltin && s.proxyReady() {
		s.triggerBindAsync()
	}
	respond(w, s.buildProxyStatus(), nil)
}

func (s *Server) testProxyNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	node, ok := s.proxyCat.FindNode(id)
	mgr := s.proxyMgr
	s.mu.RUnlock()
	if !ok {
		failProxyError(w, proxy.ErrNodeNotFound)
		return
	}
	if mgr == nil {
		failCode(w, http.StatusServiceUnavailable, proxy.CodeProxyUnavailable, "代理管理器未初始化")
		return
	}
	res := mgr.TestNode(r.Context(), node, proxy.ProbeOptions{
		Timeout: 10 * time.Second,
	})
	respond(w, res, nil)
}

func (s *Server) deleteProxyNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.RLock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	s.mu.RUnlock()

	idx := -1
	for i, n := range curCat.Nodes {
		if n.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		failProxyError(w, proxy.ErrNodeNotFound)
		return
	}
	if curProf.Mode == proxy.ModeBuiltin && curProf.ActiveNodeID == id {
		failCode(w, http.StatusConflict, codeActiveNodeInUse, "当前正在使用该节点，请先切换到其他节点或代理模式后再删除")
		return
	}

	nextCat := curCat
	nextCat.Nodes = make([]proxy.Node, 0, len(curCat.Nodes)-1)
	nextCat.Nodes = append(nextCat.Nodes, curCat.Nodes[:idx]...)
	nextCat.Nodes = append(nextCat.Nodes, curCat.Nodes[idx+1:]...)

	nextProf := curProf
	if nextProf.ActiveNodeID == id {
		nextProf.ActiveNodeID = ""
	}
	nextProf.Revision++

	if err := proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, nextProf, nextCat); err != nil {
		failProxyError(w, err)
		return
	}
	s.mu.Lock()
	s.proxyProf = nextProf
	s.proxyCat = nextCat
	s.mu.Unlock()
	if s.proxyMgr != nil {
		if nextProf.Mode != proxy.ModeBuiltin {
			_ = s.proxyMgr.Apply(r.Context(), nextProf, nextCat, nil)
		} else {
			s.proxyMgr.UpdateCatalog(nextCat)
		}
	}
	respond(w, M{"ok": true, "deleted_id": id, "revision": nextProf.Revision}, nil)
}
