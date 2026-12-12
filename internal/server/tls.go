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
	"strconv"
	"time"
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

func (s *Server) Serve(ctx context.Context) error {
	srv := &http.Server{Addr: ":" + strconv.Itoa(s.cfg.ServicePort), Handler: s, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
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
	done := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			done <- srv.ListenAndServeTLS("", "")
		} else {
			done <- srv.ListenAndServe()
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := srv.Shutdown(deadline); err != nil {
			_ = srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
