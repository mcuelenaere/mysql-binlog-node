package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/server"
)

// newTestCertificates returns a CA certificate (PEM) and a server certificate
// signed by it for the DNS name "localhost" and the IP address ::1.
func newTestCertificates(t *testing.T) (string, tls.Certificate) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv6loopback},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return string(caPEM), tls.Certificate{Certificate: [][]byte{serverDER}, PrivateKey: serverKey}
}

// startServer runs a go-mysql test server on addr that offers TLS with
// tlsConfig (none if nil) and answers queries with handler. It reports on the
// returned channel whether each client switched to TLS.
func startServer(t *testing.T, addr string, tlsConfig *tls.Config, handler server.Handler) (uint16, <-chan bool) {
	t.Helper()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv := server.NewServer("8.0.11", mysql.DEFAULT_COLLATION_ID, mysql.AUTH_NATIVE_PASSWORD, nil, tlsConfig)
	auth := server.NewInMemoryAuthenticationHandler(mysql.AUTH_NATIVE_PASSWORD)
	if err := auth.AddUser("root", "pw"); err != nil {
		t.Fatal(err)
	}
	usedTLS := make(chan bool, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				conn, err := srv.NewCustomizedConn(c, auth, handler)
				if err != nil {
					return
				}
				_, isTLS := conn.Conn.Conn.(*tls.Conn)
				usedTLS <- isTLS
				for conn.HandleCommand() == nil {
				}
			}()
		}
	}()

	return uint16(ln.Addr().(*net.TCPAddr).Port), usedTLS
}

// nextConnUsedTLS waits for the next client of a startServer server.
func nextConnUsedTLS(t *testing.T, usedTLS <-chan bool) bool {
	t.Helper()
	select {
	case isTLS := <-usedTLS:
		return isTLS
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a connection to the test server")
		return false
	}
}

// binlogHandler answers the binlog_format and binlog position queries, so
// NewSyncer succeeds and canal goes on to start its BinlogSyncer, which opens
// a second connection.
type binlogHandler struct{ server.EmptyHandler }

func (h binlogHandler) HandleQuery(query string) (*mysql.Result, error) {
	var names []string
	var row []any
	switch query {
	case "SHOW GLOBAL VARIABLES LIKE 'binlog_format';":
		names, row = []string{"Variable_name", "Value"}, []any{"binlog_format", "ROW"}
	case "SHOW MASTER STATUS":
		names, row = []string{"File", "Position"}, []any{"mysql-bin.000001", 4}
	default:
		return h.EmptyHandler.HandleQuery(query)
	}
	rs, err := mysql.BuildSimpleTextResultset(names, [][]any{row})
	if err != nil {
		return nil, err
	}
	return mysql.NewResult(rs), nil
}

func TestNewSyncerTLS(t *testing.T) {
	caPEM, cert := newTestCertificates(t)
	serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}}

	config := func(hostname string, port uint16, tlsConfig *MysqlBinlogTLSConfig) MysqlBinlogConfig {
		return MysqlBinlogConfig{
			Hostname:     hostname,
			Port:         port,
			Username:     "root",
			Password:     "pw",
			TableRegexes: []string{".*"},
			TLS:          tlsConfig,
		}
	}
	newSyncer := func(t *testing.T, hostname string, port uint16, tlsConfig *MysqlBinlogTLSConfig) error {
		t.Helper()
		_, err := NewSyncer(config(hostname, port, tlsConfig))
		if err == nil {
			t.Fatal("expected NewSyncer to fail at the test server's binlog_format query, got nil error")
		}
		return err
	}

	// server.EmptyHandler answers every query with this error, so seeing it
	// means the TLS handshake and authentication succeeded.
	const queryRejected = "not supported now"

	t.Run("verifies the server certificate against serverName", func(t *testing.T) {
		port, usedTLS := startServer(t, "127.0.0.1:0", serverTLS, server.EmptyHandler{})
		err := newSyncer(t, "127.0.0.1", port, &MysqlBinlogTLSConfig{CA: caPEM, ServerName: "localhost"})
		if !strings.Contains(err.Error(), queryRejected) {
			t.Fatalf("expected the handshake to succeed, got %v", err)
		}
		if !nextConnUsedTLS(t, usedTLS) {
			t.Fatal("expected the connection to use TLS")
		}
	})

	// The ::1 rows check that a bare or bracketed IPv6 literal gives a valid
	// address and is verified against the certificate's IP SAN.
	for _, tc := range []struct{ hostname, listen string }{
		{"localhost", "127.0.0.1:0"},
		{"::1", "[::1]:0"},
		{"[::1]", "[::1]:0"},
	} {
		t.Run("uses TLS for the query and binlog connections to "+tc.hostname, func(t *testing.T) {
			if ln, err := net.Listen("tcp", tc.listen); err != nil {
				t.Skipf("cannot listen on %s: %v", tc.listen, err)
			} else {
				_ = ln.Close()
			}
			port, usedTLS := startServer(t, tc.listen, serverTLS, binlogHandler{})
			if _, err := NewSyncer(config(tc.hostname, port, &MysqlBinlogTLSConfig{CA: caPEM})); err != nil {
				t.Fatal(err)
			}
			for _, conn := range []string{"query", "binlog"} {
				if !nextConnUsedTLS(t, usedTLS) {
					t.Fatalf("expected the %s connection to use TLS", conn)
				}
			}
		})
	}

	t.Run("rejects a certificate that does not name the host", func(t *testing.T) {
		port, _ := startServer(t, "127.0.0.1:0", serverTLS, server.EmptyHandler{})
		err := newSyncer(t, "127.0.0.1", port, &MysqlBinlogTLSConfig{CA: caPEM})
		if !strings.Contains(err.Error(), "certificate is valid for ::1, not 127.0.0.1") {
			t.Fatalf("expected a hostname verification error, got %v", err)
		}
	})

	t.Run("rejects a certificate from an untrusted CA", func(t *testing.T) {
		port, _ := startServer(t, "127.0.0.1:0", serverTLS, server.EmptyHandler{})
		err := newSyncer(t, "localhost", port, &MysqlBinlogTLSConfig{})
		if !strings.Contains(err.Error(), "certificate signed by unknown authority") {
			t.Fatalf("expected an unknown authority error, got %v", err)
		}
	})

	t.Run("rejects a CA without certificates", func(t *testing.T) {
		err := newSyncer(t, "localhost", 1, &MysqlBinlogTLSConfig{CA: "not a certificate"})
		if !strings.Contains(err.Error(), "tls.ca contains no valid PEM certificate") {
			t.Fatalf("expected a CA parse error, got %v", err)
		}
	})

	t.Run("rejects a server without TLS", func(t *testing.T) {
		port, _ := startServer(t, "127.0.0.1:0", nil, server.EmptyHandler{})
		err := newSyncer(t, "localhost", port, &MysqlBinlogTLSConfig{CA: caPEM})
		if !strings.Contains(err.Error(), "does not support TLS") {
			t.Fatalf("expected a missing TLS error, got %v", err)
		}
	})

	t.Run("stays plaintext without tls", func(t *testing.T) {
		port, usedTLS := startServer(t, "127.0.0.1:0", serverTLS, server.EmptyHandler{})
		err := newSyncer(t, "localhost", port, nil)
		if !strings.Contains(err.Error(), queryRejected) {
			t.Fatalf("expected the plaintext connection to succeed, got %v", err)
		}
		if nextConnUsedTLS(t, usedTLS) {
			t.Fatal("expected the connection not to use TLS")
		}
	})
}
