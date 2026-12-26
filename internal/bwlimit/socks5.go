package bwlimit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const handshakeTimeout = 15 * time.Second

type upstreamProxy struct {
	scheme   string
	address  string
	username string
	password string
	hasAuth  bool
}

type Forwarder struct {
	coord     *Coordinator
	accountID string
	upstream  upstreamProxy
	onWait    func(time.Duration)
	listener  net.Listener
	username  string
	password  string
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	clients   map[net.Conn]struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// onWait 按连接并发调用且应快速返回；长等待按不超过 100ms 的间隔持续通知。
func StartForwarder(coord *Coordinator, accountID string, upstreamProxyURL string, onWait func(time.Duration)) (*Forwarder, error) {
	if coord == nil {
		return nil, errors.New("bwlimit: coordinator is required")
	}
	upstream, err := parseUpstream(upstreamProxyURL)
	if err != nil {
		return nil, err
	}
	var credentials [32]byte
	if _, err := rand.Read(credentials[:]); err != nil {
		return nil, fmt.Errorf("bwlimit: generate credentials: %w", err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("bwlimit: listen: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &Forwarder{
		coord: coord, accountID: accountID, upstream: upstream, onWait: onWait,
		listener: ln, username: hex.EncodeToString(credentials[:16]), password: hex.EncodeToString(credentials[16:]),
		ctx: ctx, cancel: cancel, clients: make(map[net.Conn]struct{}),
	}
	f.wg.Add(1)
	go f.accept()
	return f, nil
}

func (f *Forwarder) ProxyURL() string {
	return (&url.URL{Scheme: "socks5", Host: f.listener.Addr().String(), User: url.UserPassword(f.username, f.password)}).String()
}

func (f *Forwarder) ActiveConns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.clients)
}

func (f *Forwarder) Close() error {
	f.closeOnce.Do(func() {
		f.cancel()
		f.closeErr = f.listener.Close()
		f.wg.Wait()
	})
	return f.closeErr
}

func (f *Forwarder) accept() {
	defer f.wg.Done()
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		if f.ctx.Err() != nil {
			_ = client.Close()
			return
		}
		f.mu.Lock()
		f.clients[client] = struct{}{}
		f.mu.Unlock()
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			defer func() {
				_ = client.Close()
				f.mu.Lock()
				delete(f.clients, client)
				f.mu.Unlock()
			}()
			f.serve(client)
		}()
	}
}

func (f *Forwarder) serve(client net.Conn) {
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	stopClient := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClient()
	_ = client.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := f.authenticate(client); err != nil {
		return
	}
	var request [4]byte
	if _, err := io.ReadFull(client, request[:]); err != nil || request[0] != 5 || request[2] != 0 {
		return
	}
	if request[1] != 1 {
		_ = socksReply(client, 7)
		return
	}
	target, err := readSOCKSAddress(client, request[3])
	if err != nil {
		_ = socksReply(client, 8)
		return
	}
	if _, err := encodeSOCKSAddress(target); err != nil {
		_ = socksReply(client, 8)
		return
	}
	upstream, err := f.upstream.dial(ctx, target)
	if err != nil {
		_ = socksReply(client, 5)
		return
	}
	defer upstream.Close()
	stopUpstream := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stopUpstream()
	if err := socksReply(client, 0); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})
	uploadDone := make(chan struct{})
	go func() {
		defer close(uploadDone)
		if _, err := io.Copy(upstream, client); err != nil {
			cancel()
			return
		}
		if half, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}()
	buf := make([]byte, chunkSize)
	for {
		n, readErr := upstream.Read(buf)
		if n > 0 {
			if _, err := f.coord.wait(ctx, f.accountID, n, f.onWait); err != nil {
				break
			}
			if err := writeFull(client, buf[:n]); err != nil {
				break
			}
		}
		if readErr != nil {
			break
		}
	}
	cancel()
	_ = client.Close()
	_ = upstream.Close()
	<-uploadDone
}

func (f *Forwarder) authenticate(conn net.Conn) error {
	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return err
	}
	if greeting[0] != 5 || greeting[1] == 0 {
		return errors.New("bwlimit: invalid SOCKS5 greeting")
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	if !bytes.Contains(methods, []byte{2}) {
		_ = writeFull(conn, []byte{5, 255})
		return errors.New("bwlimit: username/password authentication required")
	}
	if err := writeFull(conn, []byte{5, 2}); err != nil {
		return err
	}
	var auth [2]byte
	if _, err := io.ReadFull(conn, auth[:]); err != nil {
		return err
	}
	if auth[0] != 1 || auth[1] == 0 {
		_ = writeFull(conn, []byte{1, 1})
		return errors.New("bwlimit: invalid authentication request")
	}
	username := make([]byte, int(auth[1]))
	if _, err := io.ReadFull(conn, username); err != nil {
		return err
	}
	var length [1]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		return err
	}
	password := make([]byte, int(length[0]))
	if _, err := io.ReadFull(conn, password); err != nil {
		return err
	}
	userOK := subtle.ConstantTimeCompare(username, []byte(f.username))
	passOK := subtle.ConstantTimeCompare(password, []byte(f.password))
	if userOK&passOK != 1 {
		_ = writeFull(conn, []byte{1, 1})
		return errors.New("bwlimit: authentication failed")
	}
	return writeFull(conn, []byte{1, 0})
}

func socksReply(conn net.Conn, status byte) error {
	return writeFull(conn, []byte{5, status, 0, 1, 0, 0, 0, 0, 0, 0})
}

func writeFull(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func validHost(host string) bool {
	return host != "" && !strings.ContainsAny(host, "\x00\r\n\t /?#@")
}

func readSOCKSAddress(r io.Reader, atyp byte) (string, error) {
	var host string
	switch atyp {
	case 1, 4:
		n := net.IPv4len
		if atyp == 4 {
			n = net.IPv6len
		}
		ip := make(net.IP, n)
		if _, err := io.ReadFull(r, ip); err != nil {
			return "", err
		}
		host = ip.String()
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(r, length[:]); err != nil {
			return "", err
		}
		domain := make([]byte, int(length[0]))
		if _, err := io.ReadFull(r, domain); err != nil {
			return "", err
		}
		host = string(domain)
	default:
		return "", errors.New("bwlimit: unsupported SOCKS5 address type")
	}
	if !validHost(host) {
		return "", errors.New("bwlimit: invalid SOCKS5 host")
	}
	var port [2]byte
	if _, err := io.ReadFull(r, port[:]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port[0])<<8|int(port[1]))), nil
}

func encodeSOCKSAddress(target string) ([]byte, error) {
	host, portText, err := net.SplitHostPort(target)
	if err != nil || !validHost(host) {
		return nil, errors.New("bwlimit: invalid target address")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("bwlimit: invalid target port")
	}
	var address []byte
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			address = append([]byte{1}, v4...)
		} else {
			address = append([]byte{4}, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return nil, errors.New("bwlimit: target hostname too long")
		}
		address = append([]byte{3, byte(len(host))}, host...)
	}
	return append(address, byte(port>>8), byte(port)), nil
}

func parseUpstream(raw string) (upstreamProxy, error) {
	if raw == "" {
		return upstreamProxy{}, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return upstreamProxy{}, errors.New("bwlimit: invalid upstream proxy URL")
	}
	if u.Scheme != "socks5" && u.Scheme != "socks5h" && u.Scheme != "http" {
		return upstreamProxy{}, errors.New("bwlimit: unsupported upstream proxy scheme (supported: socks5, socks5h, http)")
	}
	if !validHost(u.Hostname()) || u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return upstreamProxy{}, errors.New("bwlimit: invalid upstream proxy URL")
	}
	port := u.Port()
	if port == "" {
		port = "1080"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return upstreamProxy{}, errors.New("bwlimit: invalid upstream proxy port")
	}
	upstream := upstreamProxy{scheme: u.Scheme, address: net.JoinHostPort(u.Hostname(), port), hasAuth: u.User != nil}
	if u.User != nil {
		upstream.username = u.User.Username()
		upstream.password, _ = u.User.Password()
		if u.Scheme != "http" && (len(upstream.username) == 0 || len(upstream.username) > 255 || len(upstream.password) == 0 || len(upstream.password) > 255) {
			return upstreamProxy{}, errors.New("bwlimit: SOCKS5 credentials must each contain 1 to 255 bytes")
		}
	}
	return upstream, nil
}

func (p upstreamProxy) dial(ctx context.Context, target string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: handshakeTimeout}
	if p.scheme == "" {
		return dialer.DialContext(ctx, "tcp", target)
	}
	handshakeCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn, err := dialer.DialContext(handshakeCtx, "tcp", p.address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(handshakeCtx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := handshakeCtx.Deadline()
	_ = conn.SetDeadline(deadline)
	var result net.Conn = conn
	if p.scheme == "http" {
		result, err = p.connectHTTP(conn, target)
	} else {
		err = p.connectSOCKS(conn, target)
	}
	if err == nil {
		err = handshakeCtx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !stop() {
		_ = conn.Close()
		return nil, context.Canceled
	}
	_ = conn.SetDeadline(time.Time{})
	return result, nil
}

func (p upstreamProxy) connectSOCKS(conn net.Conn, target string) error {
	method := byte(0)
	if p.hasAuth {
		method = 2
	}
	if err := writeFull(conn, []byte{5, 1, method}); err != nil {
		return err
	}
	var response [2]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil {
		return err
	}
	if response != [2]byte{5, method} {
		return errors.New("bwlimit: upstream SOCKS5 authentication method rejected")
	}
	if p.hasAuth {
		auth := append([]byte{1, byte(len(p.username))}, p.username...)
		auth = append(auth, byte(len(p.password)))
		auth = append(auth, p.password...)
		if err := writeFull(conn, auth); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, response[:]); err != nil {
			return err
		}
		if response != [2]byte{1, 0} {
			return errors.New("bwlimit: upstream SOCKS5 authentication failed")
		}
	}
	address, err := encodeSOCKSAddress(target)
	if err != nil {
		return err
	}
	if err := writeFull(conn, append([]byte{5, 1, 0}, address...)); err != nil {
		return err
	}
	var reply [4]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return err
	}
	if reply[0] != 5 || reply[1] != 0 || reply[2] != 0 {
		return errors.New("bwlimit: upstream SOCKS5 CONNECT rejected")
	}
	_, err = readSOCKSAddress(conn, reply[3])
	return err
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c *bufferedConn) CloseWrite() error {
	return c.Conn.(*net.TCPConn).CloseWrite()
}

func (p upstreamProxy) connectHTTP(conn net.Conn, target string) (net.Conn, error) {
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: make(http.Header)}
	if p.hasAuth {
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(p.username+":"+p.password)))
	}
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	var header []byte
	for {
		line, err := reader.ReadSlice('\n')
		header = append(header, line...)
		if len(header) > 64*1024 {
			return nil, errors.New("bwlimit: upstream CONNECT headers too large")
		}
		if err != nil && err != bufio.ErrBufferFull {
			return nil, err
		}
		if bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\n")) {
			break
		}
	}
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(header)), req)
	if err != nil {
		return nil, errors.New("bwlimit: invalid upstream CONNECT response")
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bwlimit: upstream CONNECT rejected with status %d", response.StatusCode)
	}
	// CONNECT 响应和首批隧道数据可能在同一次 TCP 读取中到达。
	return &bufferedConn{Conn: conn, reader: reader}, nil
}
