package queuetest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// TLSServer is a throwaway Redis that only speaks TLS, with a private CA.
type TLSServer struct {
	// Addr is host:port; the certificate is valid for ServerName and 127.0.0.1.
	Addr string
	// CAFile is a PEM bundle holding the private CA.
	CAFile string
	// ServerName is a DNS name in the certificate.
	ServerName string
}

// StartTLSServer starts redis:7-alpine with TLS only (certificates generated
// for this call) and registers its removal with t.Cleanup. The test skips
// without Docker, and fails with ALERT_RELAY_REQUIRE_REDIS=1.
func StartTLSServer(t testing.TB) *TLSServer {
	t.Helper()
	const serverName = "redis.test.internal"
	caPEM, certPEM, keyPEM := makeCerts(t, serverName)

	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		unavailable(t, fmt.Sprintf("%s (%v)", SkipMessage, err))
	}
	defer func() { _ = provider.Close() }()
	hctx, hcancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer hcancel()
	if err := provider.Health(hctx); err != nil {
		unavailable(t, fmt.Sprintf("%s (%v)", SkipMessage, err))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	file := func(name string, b []byte) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: bytes.NewReader(b), ContainerFilePath: "/certs/" + name, FileMode: 0o644}
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:        RedisImage,
		ExposedPorts: []string{"6379/tcp"},
		Files:        []testcontainers.ContainerFile{file("ca.crt", caPEM), file("server.crt", certPEM), file("server.key", keyPEM)},
		Cmd: []string{
			"redis-server", "--port", "0", "--tls-port", "6379", "--tls-auth-clients", "no",
			"--tls-cert-file", "/certs/server.crt", "--tls-key-file", "/certs/server.key", "--tls-ca-cert-file", "/certs/ca.crt",
			"--save", "", "--appendonly", "no",
		},
		WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(2 * time.Minute),
		Started:    true,
	})
	if err != nil {
		detail := err.Error()
		if ctr != nil {
			if r, lerr := ctr.Logs(context.Background()); lerr == nil {
				b, _ := io.ReadAll(io.LimitReader(r, 4096))
				_ = r.Close()
				detail += ": " + string(b)
			}
			_ = ctr.Terminate(context.Background())
		}
		unavailable(t, fmt.Sprintf("%s (start tls redis: %s)", SkipMessage, detail))
	}
	t.Cleanup(func() {
		c, cc := context.WithTimeout(context.Background(), time.Minute)
		defer cc()
		_ = ctr.Terminate(c)
	})
	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatalf("container host: %v", err)
	}
	mapped, err := ctr.MappedPort(ctx, "6379/tcp")
	if err != nil {
		t.Fatalf("container port: %v", err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}
	return &TLSServer{Addr: net.JoinHostPort(host, mapped.Port()), CAFile: caFile, ServerName: serverName}
}

// makeCerts returns a CA certificate and a server certificate (and key) signed
// by it, valid for serverName, localhost and 127.0.0.1, all PEM.
func makeCerts(t testing.TB, serverName string) (caPEM, certPEM, keyPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "alert-relay test ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse ca: %v", err)
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: serverName},
		DNSNames: []string{serverName, "localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("server cert: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(srvKey)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	enc := func(typ string, der []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}) }
	return enc("CERTIFICATE", caDER), enc("CERTIFICATE", srvDER), enc("PRIVATE KEY", keyDER)
}
