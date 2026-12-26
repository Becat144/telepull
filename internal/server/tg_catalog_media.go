package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"go.etcd.io/bbolt"
	xproxy "golang.org/x/net/proxy"
)

const (
	tgDesktopAppID   = 2040
	tgDesktopAppHash = "b18441a1ff607e10a989891a5462e627"
	tgThumbQueueCap  = 64
	tgStreamChunk    = 512 * 1024 // 512 KiB aligned for MTProto upload.getFile
)

type tgCatalogDoc struct {
	ID            int64
	AccessHash    int64
	FileReference []byte
	DCID          int
	Size          int64
	MimeType      string
	FileName      string
	BestThumbType string
}

func parseCatalogDoc(raw string) (tgCatalogDoc, bool) {
	if len(raw) == 0 || len(raw) > 4<<20 {
		return tgCatalogDoc{}, false
	}
	var msg struct {
		Raw struct {
			Media struct {
				Document tgDocJSON
			}
		}
		Media struct {
			Document tgDocJSON
		}
	}
	if json.Unmarshal([]byte(raw), &msg) != nil {
		return tgCatalogDoc{}, false
	}
	doc := msg.Raw.Media.Document
	if doc.ID == 0 {
		doc = msg.Media.Document
	}
	if doc.ID == 0 || doc.DCID <= 0 {
		return tgCatalogDoc{}, false
	}
	ref, _ := base64.StdEncoding.DecodeString(doc.FileReference)
	out := tgCatalogDoc{
		ID:            doc.ID,
		AccessHash:    doc.AccessHash,
		FileReference: ref,
		DCID:          doc.DCID,
		Size:          doc.Size,
		MimeType:      doc.MimeType,
		BestThumbType: pickBestThumbType(doc.Thumbs),
	}
	for _, attr := range doc.Attributes {
		if attr.FileName != "" {
			out.FileName = attr.FileName
			break
		}
	}
	return out, true
}

type tgDocJSON struct {
	ID            int64  `json:"ID"`
	AccessHash    int64  `json:"AccessHash"`
	FileReference string `json:"FileReference"`
	DCID          int    `json:"DCID"`
	Size          int64  `json:"Size"`
	MimeType      string `json:"MimeType"`
	Thumbs        []struct {
		Type string `json:"Type"`
		W    int    `json:"W"`
		H    int    `json:"H"`
		Size int    `json:"Size"`
	} `json:"Thumbs"`
	Attributes []struct {
		FileName string `json:"FileName"`
	} `json:"Attributes"`
}

func pickBestThumbType(thumbs []struct {
	Type string `json:"Type"`
	W    int    `json:"W"`
	H    int    `json:"H"`
	Size int    `json:"Size"`
}) string {
	order := []string{"m", "x", "l", "y", "s"}
	avail := map[string]bool{}
	for _, t := range thumbs {
		if t.Type != "" && t.Type != "i" {
			avail[t.Type] = true
		}
	}
	for _, want := range order {
		if avail[want] {
			return want
		}
	}
	return ""
}

// ---------- TDL BoltDB 会话只读加载 ----------

type memSessionStorage struct {
	mu   sync.RWMutex
	data []byte
}

func (m *memSessionStorage) LoadSession(_ context.Context) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.data) == 0 {
		return nil, session.ErrNotFound
	}
	out := make([]byte, len(m.data))
	copy(out, m.data)
	return out, nil
}

func (m *memSessionStorage) StoreSession(_ context.Context, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = append(m.data[:0], data...)
	return nil
}

func (s *Server) loadTDLSessionBytes() ([]byte, error) {
	candidates := []string{
		filepath.Join(s.cfg.PkgVar, "tdl_home", "control", "data", "control"),
		filepath.Join(s.cfg.PkgVar, "tdl_home", "download", "data", "download"),
	}
	for _, dbPath := range candidates {
		if _, err := os.Stat(dbPath); err != nil {
			continue
		}
		db, err := bbolt.Open(dbPath, 0600, &bbolt.Options{ReadOnly: true, Timeout: 2 * time.Second})
		if err != nil {
			continue
		}
		var found []byte
		_ = db.View(func(tx *bbolt.Tx) error {
			return tx.ForEach(func(_ []byte, b *bbolt.Bucket) error {
				if len(found) > 0 || b == nil {
					return nil
				}
				return b.ForEach(func(_, v []byte) error {
					if len(found) > 0 || len(v) < 32 {
						return nil
					}
					if bytes.Contains(v, []byte(`"AuthKey"`)) && bytes.Contains(v, []byte(`"DC"`)) {
						var loader struct {
							Version int          `json:"Version"`
							Data    session.Data `json:"Data"`
						}
						if json.Unmarshal(v, &loader) == nil && len(loader.Data.AuthKey) > 0 {
							found = append([]byte(nil), v...)
						}
					}
					return nil
				})
			})
		})
		_ = db.Close()
		if len(found) > 0 {
			return found, nil
		}
	}
	return nil, session.ErrNotFound
}

// ---------- MTProto 客户端与代理拨号 ----------

type tgThumbJob struct {
	itemID    int64
	doc       tgCatalogDoc
	thumbType string
}

type tgMediaRuntime struct {
	server *Server

	mu          sync.Mutex
	client      *telegram.Client
	cancel      context.CancelFunc
	readyCh     chan struct{}
	readyErr    error
	proxyURL    string
	release     func()
	pools       *mediaPools
	diagnostics [64]mediaFailure
	nextFailure int

	qMu     sync.Mutex
	pending map[int64]bool
	queue   chan tgThumbJob
	started bool
}

func (s *Server) ensureTGMedia() *tgMediaRuntime {
	v, _ := s.extState.LoadOrStore("tg_media", &tgMediaRuntime{
		server:  s,
		pending: map[int64]bool{},
		queue:   make(chan tgThumbJob, tgThumbQueueCap),
	})
	rt := v.(*tgMediaRuntime)
	rt.qMu.Lock()
	if !rt.started {
		rt.started = true
		for i := 0; i < 2; i++ {
			go rt.thumbWorker()
		}
	}
	rt.qMu.Unlock()
	return rt
}

func (s *Server) catalogThumbCacheDir() string {
	return filepath.Join(s.cfg.PkgVar, "cache", "catalog-thumbs")
}

func (s *Server) catalogThumbCachePath(itemID int64) string {
	return filepath.Join(s.catalogThumbCacheDir(), fmt.Sprintf("%d.jpg", itemID))
}

func (s *Server) clearCatalogThumbCache() {
	_ = os.RemoveAll(s.catalogThumbCacheDir())
}

func (rt *tgMediaRuntime) currentProxy(ctx context.Context) (string, func(), error) {
	if rt.server.proxyMgr != nil {
		lease, err := rt.server.proxyMgr.Acquire(ctx)
		if err != nil {
			return "", func() {}, err
		}
		if lease == nil {
			return "", func() {}, proxy.ErrProxyUnavailable
		}
		rel := lease.Release
		if rel == nil {
			rel = func() {}
		}
		return lease.URL, rel, nil
	}
	rt.server.mu.RLock()
	ext := rt.server.proxy
	rt.server.mu.RUnlock()
	return ext, func() {}, nil
}

func dialWithProxy(ctx context.Context, network, addr, proxyURL string) (net.Conn, error) {
	base := &net.Dialer{Timeout: 12 * time.Second, KeepAlive: 30 * time.Second}
	if strings.TrimSpace(proxyURL) == "" {
		return base.DialContext(ctx, network, addr)
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h":
		dialer, err := xproxy.FromURL(u, base)
		if err != nil {
			return nil, err
		}
		if cd, ok := dialer.(xproxy.ContextDialer); ok {
			return cd.DialContext(ctx, network, addr)
		}
		return dialer.Dial(network, addr)
	case "http", "https":
		conn, err := base.DialContext(ctx, "tcp", u.Host)
		if err != nil {
			return nil, err
		}
		req := &http.Request{
			Method: http.MethodConnect,
			URL:    &url.URL{Opaque: addr},
			Host:   addr,
			Header: make(http.Header),
		}
		if u.User != nil {
			pwd, _ := u.User.Password()
			cred := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pwd))
			req.Header.Set("Proxy-Authorization", "Basic "+cred)
		}
		if err := req.Write(conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			_ = conn.Close()
			return nil, fmt.Errorf("HTTP 代理 CONNECT 失败: %s", resp.Status)
		}
		return conn, nil
	default:
		return base.DialContext(ctx, network, addr)
	}
}

func (rt *tgMediaRuntime) getClient(ctx context.Context) (*telegram.Client, error) {
	proxyURL, release, err := rt.currentProxy(ctx)
	if err != nil {
		return nil, err
	}

	rt.mu.Lock()
	if rt.client != nil && rt.proxyURL == proxyURL {
		select {
		case <-rt.readyCh:
			if rt.readyErr == nil {

				c := rt.client
				rt.mu.Unlock()
				release()
				return c, nil
			}
		default:
			readyCh := rt.readyCh
			c := rt.client
			rt.mu.Unlock()
			release()
			select {
			case <-readyCh:
				rt.mu.Lock()
				rErr := rt.readyErr
				if rErr == nil && rt.client != c {
					rErr = io.ErrClosedPipe
				}
				rt.mu.Unlock()
				if rErr != nil {
					return nil, rErr
				}
				return c, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}

	// 关闭旧连接
	if rt.cancel != nil {
		rt.cancel()
	}
	if rt.release != nil {
		rt.release()
		rt.release = nil
	}

	sessBytes, err := rt.server.loadTDLSessionBytes()
	if err != nil {
		rt.mu.Unlock()
		release()
		return nil, err
	}
	mem := &memSessionStorage{data: sessBytes}

	parentCtx := rt.server.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	runCtx, cancel := context.WithCancel(parentCtx)
	readyCh := make(chan struct{})

	client := telegram.NewClient(tgDesktopAppID, tgDesktopAppHash, telegram.Options{
		SessionStorage: mem,
		NoUpdates:      true,
		Resolver: dcs.Plain(dcs.PlainOptions{
			Dial: func(dCtx context.Context, network, addr string) (net.Conn, error) {
				return dialWithProxy(dCtx, network, addr, proxyURL)
			},
		}),
	})

	rt.client = client
	rt.cancel = cancel
	rt.readyCh = readyCh
	rt.readyErr = nil
	rt.proxyURL = proxyURL
	rt.release = release
	pools := newMediaPools()
	rt.pools = pools
	rt.mu.Unlock()

	go func() {
		err := client.Run(runCtx, func(cCtx context.Context) error {
			close(readyCh)
			<-cCtx.Done()
			return cCtx.Err()
		})
		pools.close()
		rt.mu.Lock()
		if rt.client != client {
			select {
			case <-readyCh:
			default:
				close(readyCh)
			}
		}
		if rt.client == client {
			select {
			case <-readyCh:
			default:
				rt.readyErr = err
				close(readyCh)
			}
			rt.client = nil
			rt.cancel = nil
			if rt.release != nil {
				rt.release()
				rt.release = nil
			}
		}
		rt.mu.Unlock()
	}()

	select {
	case <-readyCh:
		rt.mu.Lock()
		rErr := rt.readyErr
		if rErr == nil && rt.client != client {
			rErr = io.ErrClosedPipe
		}
		rt.mu.Unlock()
		if rErr != nil {
			return nil, rErr
		}
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// 每个 Telegram 客户端独享一组连接。只串行化新建连接和授权，读取可以并发。
type mediaPools struct {
	mu      sync.Mutex
	opening chan struct{}
	conns   map[int]telegram.CloseInvoker
	waits   map[int]time.Time
}

func newMediaPools() *mediaPools {
	return &mediaPools{opening: make(chan struct{}, 1), conns: make(map[int]telegram.CloseInvoker), waits: make(map[int]time.Time)}
}

func (p *mediaPools) close() {
	p.mu.Lock()
	old := p.conns
	p.conns = nil
	p.mu.Unlock()
	for _, dc := range old {
		_ = dc.Close()
	}
}

func (p *mediaPools) lookup(id int) (telegram.CloseInvoker, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns == nil {
		return nil, io.ErrClosedPipe
	}
	if d := time.Until(p.waits[id]); d > 0 {
		return nil, tgerr.New(420, fmt.Sprintf("FLOOD_WAIT_%d", int(d/time.Second)+1))
	}
	return p.conns[id], nil
}

func (p *mediaPools) get(ctx context.Context, id int, open func() (telegram.CloseInvoker, error)) (telegram.CloseInvoker, error) {
	if dc, err := p.lookup(id); dc != nil || err != nil {
		return dc, err
	}
	select {
	case p.opening <- struct{}{}:
		defer func() { <-p.opening }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dc, err := p.lookup(id); dc != nil || err != nil {
		return dc, err
	}
	dc, err := open()
	if err != nil {
		p.cooldown(id, err)
		return nil, err
	}
	p.mu.Lock()
	if p.conns == nil {
		p.mu.Unlock()
		_ = dc.Close()
		return nil, io.ErrClosedPipe
	}
	p.conns[id] = dc
	p.mu.Unlock()
	return dc, nil
}

func (p *mediaPools) cooldown(id int, err error) {
	if wait := parseFloodWait(err); wait > 0 {
		p.mu.Lock()
		until := time.Now().Add(wait)
		if until.After(p.waits[id]) {
			p.waits[id] = until
		}
		p.mu.Unlock()
	}
}

func (rt *tgMediaRuntime) fetchFilePart(ctx context.Context, doc tgCatalogDoc, thumbSize string, offset int64, limit int) ([]byte, error) {
	client, err := rt.getClient(ctx)
	if err != nil {
		return nil, err
	}
	rt.mu.Lock()
	pools := rt.pools
	current := rt.client == client
	rt.mu.Unlock()
	if !current {
		return nil, io.ErrClosedPipe
	}
	dc, err := pools.get(ctx, doc.DCID, func() (telegram.CloseInvoker, error) {
		if client.Config().ThisDC == doc.DCID {
			return client.Pool(3)
		}
		return client.DC(ctx, doc.DCID, 3)
	})
	if err != nil {
		return nil, err
	}
	data, err := readMediaPart(ctx, dc, doc, thumbSize, offset, limit)
	if err != nil {
		pools.cooldown(doc.DCID, err)
	}
	return data, err
}

func readMediaPart(ctx context.Context, dc telegram.CloseInvoker, doc tgCatalogDoc, thumbSize string, offset int64, limit int) ([]byte, error) {
	res, err := tg.NewClient(dc).UploadGetFile(ctx, &tg.UploadGetFileRequest{
		Precise: true,
		Location: &tg.InputDocumentFileLocation{
			ID:            doc.ID,
			AccessHash:    doc.AccessHash,
			FileReference: doc.FileReference,
			ThumbSize:     thumbSize,
		},
		Offset: offset,
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}
	switch v := res.(type) {
	case *tg.UploadFile:
		return v.Bytes, nil
	default:
		return nil, errors.New("不支持的 Telegram 文件返回类型")
	}
}

func parseFloodWait(err error) time.Duration {
	if err == nil {
		return 0
	}
	if wait, ok := tgerr.AsFloodWait(err); ok && wait > 0 {
		return wait
	}
	msg := err.Error()
	idx := strings.Index(msg, "FLOOD_WAIT_")
	if idx < 0 {
		return 0
	}
	rest := msg[idx+len("FLOOD_WAIT_"):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 5 * time.Second
	}
	sec, _ := strconv.Atoi(rest[:end])
	if sec <= 0 {
		sec = 5
	}

	return time.Duration(sec) * time.Second
}

// ---------- 方案 A：异步限流拉取高清缩略图并落盘缓存 ----------

func (rt *tgMediaRuntime) enqueueThumb(itemID int64, doc tgCatalogDoc, thumbType string) {
	if itemID <= 0 || thumbType == "" {
		return
	}
	rt.qMu.Lock()
	if rt.pending[itemID] {
		rt.qMu.Unlock()
		return
	}
	rt.pending[itemID] = true
	rt.qMu.Unlock()

	select {
	case rt.queue <- tgThumbJob{itemID: itemID, doc: doc, thumbType: thumbType}:
	default:
		rt.qMu.Lock()
		delete(rt.pending, itemID)
		rt.qMu.Unlock()
	}
}

func (rt *tgMediaRuntime) thumbWorker() {
	for job := range rt.queue {
		cachePath := rt.server.catalogThumbCachePath(job.itemID)
		if _, err := os.Stat(cachePath); err != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			data, fetchErr := rt.fetchFilePart(ctx, job.doc, job.thumbType, 0, 512*1024)
			cancel()
			if fetchErr == nil && len(data) > 0 {
				if _, decErr := jpeg.DecodeConfig(bytes.NewReader(data)); decErr == nil {
					if mkErr := os.MkdirAll(filepath.Dir(cachePath), 0700); mkErr == nil {
						tmp := fmt.Sprintf("%s.tmp.%d", cachePath, time.Now().UnixNano())
						if os.WriteFile(tmp, data, 0600) == nil {
							_ = os.Rename(tmp, cachePath)
						}
					}
				}
			} else if fetchErr != nil && parseFloodWait(fetchErr) == 0 {
				log.Printf("[catalog-thumb] 拉取 item=%d 缩略图失败: %v", job.itemID, fetchErr)
			}
		}

		rt.qMu.Lock()
		delete(rt.pending, job.itemID)
		rt.qMu.Unlock()
		time.Sleep(120 * time.Millisecond)
	}
}

// ---------- 资源浏览远程视频流预览（支持 HTTP Range） ----------

type tgDocReadSeeker struct {
	onFailure func(string)
	ctx       context.Context
	fetch     func(context.Context, int64) ([]byte, error)
	readErr   error
	doc       tgCatalogDoc
	offset    int64

	mu     sync.Mutex
	chunks map[int64][]byte
	order  []int64
}

func (r *tgDocReadSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.offset + offset
	case io.SeekEnd:
		next = r.doc.Size + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if next < 0 {
		return 0, errors.New("negative seek")
	}
	r.offset = next
	return next, nil
}

func (r *tgDocReadSeeker) Read(p []byte) (int, error) {
	if r.offset >= r.doc.Size {
		return 0, io.EOF
	}
	chunkIdx := r.offset / tgStreamChunk
	inChunk := int(r.offset % tgStreamChunk)

	data, err := r.getChunk(chunkIdx)
	if err != nil {
		return 0, err
	}
	if inChunk >= len(data) {
		return 0, io.EOF
	}
	n := copy(p, data[inChunk:])
	r.offset += int64(n)
	return n, nil
}

func (r *tgDocReadSeeker) getChunk(idx int64) ([]byte, error) {
	r.mu.Lock()
	if b, ok := r.chunks[idx]; ok {
		r.mu.Unlock()
		return b, nil
	}
	r.mu.Unlock()

	off := idx * tgStreamChunk
	ctx, cancel := context.WithTimeout(r.ctx, 25*time.Second)
	defer cancel()
	data, err := r.fetch(ctx, off)
	if err == nil && int64(len(data)) != min(int64(tgStreamChunk), r.doc.Size-off) {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		r.readErr = err
		return nil, err
	}

	r.mu.Lock()
	if r.chunks == nil {
		r.chunks = map[int64][]byte{}
	}
	if _, exists := r.chunks[idx]; !exists {
		if len(r.order) >= 8 {
			evict := r.order[0]
			r.order = r.order[1:]
			delete(r.chunks, evict)
		}
		r.chunks[idx] = data
		r.order = append(r.order, idx)
	}
	r.mu.Unlock()
	return data, nil
}

func (s *Server) catalogVideoStream(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	rows, err := s.db.CatalogItemsByIDs(s.wave2bAccountID(), []int64{id})
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if len(rows) == 0 {
		fail(w, http.StatusNotFound, errors.New("未找到资源条目"))
		return
	}
	item := rows[0]
	s.mu.RLock()
	api, sessions := s.api, s.sessions
	s.mu.RUnlock()
	if api == nil || api.Mode() != "tdl" {
		fail(w, http.StatusNotImplemented, errors.New("当前为演示模式，不支持远程 Telegram 视频流预览"))
		return
	}
	doc, ok := parseCatalogDoc(item.RawJSON)
	if !ok || doc.Size <= 0 {
		fail(w, http.StatusNotFound, errors.New("该消息缺少可预览的视频元数据"))
		return
	}
	if doc.MimeType != "" {
		w.Header().Set("Content-Type", doc.MimeType)
	} else {
		w.Header().Set("Content-Type", "video/mp4")
	}
	name := doc.FileName
	if name == "" {
		name = fmt.Sprintf("preview_%d.mp4", item.ID)
	}
	rt := s.ensureTGMedia()
	attempt := r.URL.Query().Get("attempt")
	if r.URL.Query().Has("diagnose") {
		if msg := rt.failure(id, attempt); msg != "" {
			fail(w, http.StatusBadGateway, errors.New(msg))
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	refreshed := false
	reader := &tgDocReadSeeker{ctx: r.Context(), doc: doc}
	reader.fetch = func(ctx context.Context, off int64) ([]byte, error) {
		data, err := rt.fetchFilePart(ctx, doc, "", off, tgStreamChunk)
		if ctx.Err() == nil && transientMediaError(err) {
			data, err = rt.fetchFilePart(ctx, doc, "", off, tgStreamChunk)
		}
		if err == nil || refreshed || sessions == nil || !strings.Contains(err.Error(), "FILE_REFERENCE_") {
			return data, err
		}
		// 目录缓存可能比文件引用有效期更长，只重新读取同一条消息一次。
		refreshed = true
		req := engine.ExportRequest{PeerKey: item.PeerKey, FromID: item.MsgID, ToID: item.MsgID}
		if src, e := s.db.Source(item.SourceID); e == nil && src.AccountID == item.AccountID && src.PeerKey == item.PeerKey {
			req.ChatArg = src.TDLChatArg
		}
		result, e := sessions.Export(ctx, engine.Interactive, req)
		if e != nil {
			return nil, err
		}
		for _, msg := range result.Messages {
			fresh, ok := parseCatalogDoc(msg.JSON)
			if msg.MsgID == item.MsgID && ok && fresh.ID == doc.ID && fresh.Size == doc.Size && fresh.DCID == doc.DCID {
				doc = fresh
				return rt.fetchFilePart(ctx, doc, "", off, tgStreamChunk)
			}
		}
		return nil, err
	}
	reader.onFailure = func(msg string) { rt.recordFailure(id, attempt, msg) }
	serveCatalogStream(w, r, name, time.Unix(item.MsgDate, 0), reader)
}

// 等首段数据可用后再提交成功状态，避免取流失败仍返回空的 206。
type catalogStreamWriter struct {
	http.ResponseWriter
	status int
}

func (w *catalogStreamWriter) WriteHeader(code int) { w.status = code }

func (w *catalogStreamWriter) commit() {
	if w.status != 0 {
		w.ResponseWriter.WriteHeader(w.status)
		w.status = 0
	}
}

func (w *catalogStreamWriter) Write(p []byte) (int, error) {
	w.commit()
	return w.ResponseWriter.Write(p)
}

func serveCatalogStream(w http.ResponseWriter, r *http.Request, name string, modified time.Time, reader *tgDocReadSeeker) {
	out := &catalogStreamWriter{ResponseWriter: w}
	http.ServeContent(out, r, name, modified, reader)
	err := reader.readErr
	if err != nil && r.Context().Err() == nil {
		msg := mediaErrorMessage(err)
		if reader.onFailure != nil {
			reader.onFailure(msg)
		}
		log.Printf("[catalog-stream] item=%s offset=%d dc=%d type=%T %s", r.PathValue("id"), reader.offset, reader.doc.DCID, err, msg)
		if out.status != 0 {
			for _, h := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified"} {
				w.Header().Del(h)
			}
			fail(w, http.StatusBadGateway, errors.New(msg))
			return
		}
	}
	out.commit()
}

// 只保留近期的脱敏诊断，播放器失败时无需再次向 Telegram 取流。
type mediaFailure struct {
	id           int64
	attempt, msg string
	at           time.Time
}

func (rt *tgMediaRuntime) recordFailure(id int64, attempt, msg string) {
	if attempt == "" || len(attempt) > 64 {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.diagnostics[rt.nextFailure] = mediaFailure{id, attempt, msg, time.Now()}
	rt.nextFailure = (rt.nextFailure + 1) % len(rt.diagnostics)
}

func (rt *tgMediaRuntime) failure(id int64, attempt string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, f := range rt.diagnostics {
		if f.id == id && f.attempt == attempt && time.Since(f.at) < time.Minute {
			return f.msg
		}
	}
	return ""
}

func transientMediaError(err error) bool {
	if err == nil || parseFloodWait(err) > 0 {
		return false
	}
	if rpc, ok := tgerr.As(err); ok {
		return rpc.Code >= 500
	}
	var netErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &netErr)
}

func mediaErrorMessage(err error) string {
	switch {
	case errors.Is(err, session.ErrNotFound):
		return "无法读取 Telegram 会话，请确认账号已登录并稍后重试"
	case strings.Contains(err.Error(), "FILE_REFERENCE_"):
		return "视频引用已失效，请重新同步资源后再试"
	case parseFloodWait(err) > 0:
		return fmt.Sprintf("Telegram 限制了请求频率，请在 %d 秒后重试", int(parseFloodWait(err)/time.Second))
	case errors.Is(err, context.DeadlineExceeded):
		return "读取视频超时，请检查代理或网络后重试"
	case errors.Is(err, proxy.ErrProxyUnavailable):
		return "代理暂不可用，请检查代理运行状态"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "视频分段不完整，请重新同步资源后重试"
	}
	if rpc, ok := tgerr.As(err); ok {
		return fmt.Sprintf("Telegram 读取失败（%d %s）", rpc.Code, rpc.Type)
	}
	if transientMediaError(err) {
		return "视频连接中断，请重新预览"
	}
	return "Telegram 未能返回视频数据，请稍后重新预览"
}
