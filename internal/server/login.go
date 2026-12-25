package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

var errBusy = errors.New("已有登录流程正在进行")

type loginFlow struct {
	owner      string
	session    engine.LoginSession
	cancel     context.CancelFunc
	mu         sync.Mutex
	lastKind   string
	lastData   any
	graceTimer *time.Timer
}

func (f *loginFlow) recordEvent(kind string, data any) {
	f.mu.Lock()
	f.lastKind = kind
	f.lastData = data
	f.mu.Unlock()
}

func (f *loginFlow) lastEvent() (string, any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastKind, f.lastData
}

func (f *loginFlow) stopGrace() {
	f.mu.Lock()
	if f.graceTimer != nil {
		f.graceTimer.Stop()
		f.graceTimer = nil
	}
	f.mu.Unlock()
}

func (f *loginFlow) scheduleGrace(d time.Duration, fn func()) {
	f.mu.Lock()
	if f.graceTimer != nil {
		f.graceTimer.Stop()
	}
	f.graceTimer = time.AfterFunc(d, fn)
	f.mu.Unlock()
}

type loginRequest struct {
	Namespace string `json:"namespace"`
	Path      string `json:"path"`
}

// 流式接收 ZIP，敏感上传只进入应用私有目录。适配器在启动登录前已完成独立暂存。
func (s *Server) upload(w http.ResponseWriter, r *http.Request, v *loginRequest) error {
	const limit = 50 << 20
	r.Body = http.MaxBytesReader(w, r.Body, limit+(64<<10))
	reader, e := r.MultipartReader()
	if e != nil {
		return e
	}
	for {
		part, e := reader.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		switch part.FormName() {
		case "namespace":
			b, e := io.ReadAll(io.LimitReader(part, 32))
			if e != nil {
				return e
			}
			v.Namespace = string(b)
		case "file":
			if v.Path != "" || !strings.EqualFold(filepath.Ext(part.FileName()), ".zip") {
				return errors.New("仅支持单个 ZIP 文件")
			}
			f, e := os.CreateTemp(filepath.Join(s.cfg.PkgVar, "tmp"), "import-*.zip")
			if e != nil {
				return e
			}
			v.Path = f.Name()
			n, e := io.Copy(f, io.LimitReader(part, limit+1))
			if e = errors.Join(e, f.Close()); e != nil {
				return e
			}
			if n > limit || n == 0 {
				return errors.New("ZIP 必须非空且不能超过 50 MB")
			}
		default:
			return errors.New("仅支持无密码 Desktop 导入")
		}
	}
	if v.Path == "" {
		return errors.New("请选择 ZIP 文件")
	}
	return nil
}

func (s *Server) startLogin(w http.ResponseWriter, r *http.Request, mode string) {
	var v loginRequest
	if mode == "desktop" && strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		e := s.upload(w, r, &v)
		if v.Path != "" {
			defer os.Remove(v.Path)
		}
		if e != nil {
			fail(w, 400, e)
			return
		}
	} else {
		if r.ContentLength != 0 {
			if e := decode(r, &v); e != nil {
				fail(w, 400, e)
				return
			}
		}
		if mode == "desktop" {
			p, e := config.ValidateAllowedPath(v.Path, s.cfg.AllowedRoots)
			if e != nil || p != filepath.Clean(v.Path) {
				fail(w, 400, errors.New("请使用已授权目录中的真实路径"))
				return
			}
			info, e := os.Lstat(p)
			if e != nil || !info.IsDir() && (!info.Mode().IsRegular() || info.Size() > 50<<20) {
				fail(w, 400, errors.New("Desktop 目录或压缩包无效"))
				return
			}
			v.Path = p
		}
	}
	if v.Namespace == "" {
		v.Namespace = "control"
	}
	if v.Namespace != "control" && v.Namespace != "download" {
		fail(w, 400, errors.New("命名空间无效"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flow != nil {
		fail(w, 409, errBusy)
		return
	}
	if s.bindCancel != nil {
		s.bindCancel()
	}
	s.stopWorkers()
	s.configure(nil)
	ctx, cancel := context.WithTimeout(s.ctx, 180*time.Second)
	flow := &loginFlow{owner: auth.SessionID(r.Context()), cancel: cancel}
	s.flow = flow
	emit := func(ev engine.LoginEvent) {
		switch ev.Kind {
		case "qr":
			flow.recordEvent("login_qr", ev.Data)
			s.hub.private(flow.owner, "login_qr", ev.Data)
		case "phone", "code":
			flow.recordEvent("login_code_prompt", ev.Kind)
			s.hub.private(flow.owner, "login_code_prompt", ev.Kind)
		case "password":
			flow.recordEvent("login_need_2fa", "")
			s.hub.private(flow.owner, "login_need_2fa", "")
		case "desktop_account":
			flow.recordEvent("login_account_select", ev.Data)
			s.hub.private(flow.owner, "login_account_select", ev.Data)
		}
	}
	var e error
	switch mode {
	case "qr":
		flow.session, e = s.api.StartLoginQR(ctx, v.Namespace, emit)
	case "code":
		flow.session, e = s.api.StartLoginCode(ctx, v.Namespace, emit)
	case "desktop":
		flow.session, e = s.api.ImportDesktopUnencrypted(ctx, v.Namespace, engine.DesktopImport{Path: v.Path}, emit)
	}
	if e != nil {
		flow.stopGrace()
		cancel()
		s.flow = nil
		s.hub.private(flow.owner, "login_error", redact.RedactString(e.Error()))
		if !errors.Is(e, proxy.ErrProxyUnavailable) {
			s.bind()
		}
		failProxyError(w, e)
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer flow.stopGrace()
		defer cancel()
		err := flow.session.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.flow = nil
		if s.ctx.Err() != nil {
			return
		}
		bound := s.bind()
		if err == nil {
			err = bound
		}
		if err == nil && v.Namespace == "download" && !s.downloadOnline {
			err = engine.ErrAccountMismatch
		}
		if err != nil {
			s.hub.private(flow.owner, "login_error", redact.RedactString(err.Error()))
		} else {
			s.hub.private(flow.owner, "login_done", v.Namespace)
		}
	}()
	respond(w, nil, nil)
}

func (s *Server) loginInput(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	flow := s.flow
	s.mu.RUnlock()
	if flow == nil || flow.owner != auth.SessionID(r.Context()) {
		fail(w, 403, errors.New("当前会话没有可操作的登录流程"))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/cancel") {
		flow.stopGrace()
		flow.cancel()
		flow.session.Cancel()
		respond(w, nil, nil)
		return
	}
	var v struct {
		Input string `json:"input"`
	}
	if e := decode(r, &v); e != nil || len(v.Input) > 1024 || strings.TrimSpace(v.Input) == "" {
		fail(w, 400, errors.New("登录输入无效"))
		return
	}
	respond(w, nil, flow.session.Send(v.Input))
}
