package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
)

func localCertificate() (tls.Certificate, error) {
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return tls.Certificate{}, e
	}
	id, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if e != nil {
		return tls.Certificate{}, e
	}
	host, _ := os.Hostname()
	c := x509.Certificate{SerialNumber: id, Subject: pkix.Name{CommonName: "tg-fnos-dl"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0), DNSNames: []string{"localhost", host}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	addrs, e := net.InterfaceAddrs()
	if e != nil {
		return tls.Certificate{}, e
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok {
			c.IPAddresses = append(c.IPAddresses, network.IP)
		}
	}
	der, e := x509.CreateCertificate(rand.Reader, &c, &c, &key.PublicKey, key)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, e
}

func listenGateway(path string) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("网关套接字路径已存在非套接字文件")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0660); err != nil {
			_ = ln.Close()
			_ = os.Remove(path)
			return nil, err
		}
	}
	return ln, nil
}

func (s *Server) Serve(ctx context.Context) error {
	srv := &http.Server{Addr: net.JoinHostPort(s.cfg.ListenAddr, strconv.Itoa(s.cfg.ServicePort)), Handler: s, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	if s.cfg.TLSAutoSelfSigned || s.cfg.TLSCertFile != "" || s.cfg.TLSKeyFile != "" {
		var cert tls.Certificate
		var err error
		if s.cfg.TLSCertFile != "" || s.cfg.TLSKeyFile != "" {
			cert, err = tls.LoadX509KeyPair(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		} else {
			cert, err = localCertificate()
		}
		if err != nil {
			return err
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	}
	tcpLn, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	var gwSrv *http.Server
	var gwLn net.Listener
	if s.cfg.GatewaySocket != "" {
		gwLn, err = listenGateway(s.cfg.GatewaySocket)
		if err != nil {
			_ = tcpLn.Close()
			return err
		}
		defer os.Remove(s.cfg.GatewaySocket)
		prefix := s.cfg.GatewayPrefix
		gwSrv = &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.ServeHTTP(w, r.WithContext(auth.WithGateway(r.Context(), prefix)))
			}),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       2 * time.Minute,
			IdleTimeout:       90 * time.Second,
			MaxHeaderBytes:    32 << 10,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
	}
	servers := []*http.Server{srv}
	done := make(chan error, 2)
	go func() {
		if srv.TLSConfig != nil {
			done <- srv.ServeTLS(tcpLn, "", "")
		} else {
			done <- srv.Serve(tcpLn)
		}
	}()
	if gwSrv != nil {
		servers = append(servers, gwSrv)
		go func() { done <- gwSrv.Serve(gwLn) }()
	}
	shutdownAll := func() error {
		deadline, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var out error
		for _, h := range servers {
			if err := h.Shutdown(deadline); err != nil {
				_ = h.Close()
				out = errors.Join(out, err)
			}
		}
		return out
	}
	select {
	case err := <-done:
		_ = shutdownAll()
		for i := 1; i < len(servers); i++ {
			<-done
		}
		return err
	case <-ctx.Done():
		out := shutdownAll()
		for range servers {
			if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
				out = errors.Join(out, err)
			}
		}
		return out
	}
}
