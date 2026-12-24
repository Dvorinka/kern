package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dvorinka/kern/internal/config"
)

func selfSignedTLSFiles(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to add test certificate to pool")
	}
	return certFile, keyFile, pool
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func fetchEventually(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return string(body)
			}
			lastErr = errors.New(resp.Status)
		} else {
			lastErr = err
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("GET %s did not succeed: %v", url, lastErr)
	return ""
}

func TestListenAndServeTLSSwitch(t *testing.T) {
	certFile, keyFile, pool := selfSignedTLSFiles(t)
	addr := freeAddr(t)
	server := &http.Server{
		Addr: addr,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok"))
		}),
	}
	errCh := make(chan error, 1)
	go func() { errCh <- listenAndServe(server, &config.Config{TLSCert: certFile, TLSKey: keyFile}) }()
	t.Cleanup(func() {
		_ = server.Close()
		select {
		case err := <-errCh:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("listenAndServe returned %v", err)
			}
		case <-time.After(time.Second):
			t.Error("listenAndServe did not stop")
		}
	})
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}},
	}
	if body := fetchEventually(t, client, "https://"+addr+"/healthz"); body != "ok" {
		t.Fatalf("TLS response body = %q, want ok", body)
	}
}

func TestListenAndServeDefaultsToHTTP(t *testing.T) {
	addr := freeAddr(t)
	server := &http.Server{
		Addr: addr,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("plain"))
		}),
	}
	errCh := make(chan error, 1)
	go func() { errCh <- listenAndServe(server, &config.Config{}) }()
	t.Cleanup(func() {
		_ = server.Close()
		select {
		case err := <-errCh:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("listenAndServe returned %v", err)
			}
		case <-time.After(time.Second):
			t.Error("listenAndServe did not stop")
		}
	})
	client := &http.Client{Timeout: 2 * time.Second}
	if body := fetchEventually(t, client, "http://"+addr+"/healthz"); body != "plain" {
		t.Fatalf("HTTP response body = %q, want plain", body)
	}
}

func TestListenAndServeRejectsPartialTLSConfig(t *testing.T) {
	certFile, _, _ := selfSignedTLSFiles(t)
	err := listenAndServe(&http.Server{Addr: "127.0.0.1:0"}, &config.Config{TLSCert: certFile})
	if err == nil || !strings.Contains(err.Error(), "set together") {
		t.Fatalf("partial TLS error = %v, want pairing error", err)
	}
}
