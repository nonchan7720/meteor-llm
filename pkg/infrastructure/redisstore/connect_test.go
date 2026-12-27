package redisstore_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// server is a Redis that answers +OK (a PING +PONG), after what answer says, and keeps the commands
// and the number of connections it had.
type server struct {
	net.Listener
	// answer is called for each command but the ones that set a connection up; false closes the connection.
	answer func(cmd string) bool

	mu    sync.Mutex
	cmds  []string
	conns int
}

func serve(t *testing.T, answer func(string) bool) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{Listener: l, answer: answer}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns++
			s.mu.Unlock()
			go s.handle(conn)
		}
	}()
	return s
}

func (s *server) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	line := func() string { l, _ := r.ReadString('\n'); return strings.TrimSpace(l) }
	for {
		n, err := strconv.Atoi(strings.TrimPrefix(line(), "*"))
		if err != nil {
			return
		}
		words := make([]string, n)
		for i := range words {
			size, _ := strconv.Atoi(strings.TrimPrefix(line(), "$"))
			b := make([]byte, size+2)
			if _, err := io.ReadFull(r, b); err != nil {
				return
			}
			words[i] = string(b[:size])
		}
		cmd := strings.Join(words, " ")
		s.mu.Lock()
		s.cmds = append(s.cmds, cmd)
		s.mu.Unlock()
		name := strings.ToLower(words[0])
		reply := "+OK\r\n"
		switch name {
		case "hello":
			reply = "-ERR unknown command\r\n"
		case "ping":
			reply = "+PONG\r\n"
		}
		if name != "hello" && name != "client" && s.answer != nil && !s.answer(cmd) {
			return
		}
		if _, err := io.WriteString(conn, reply); err != nil {
			return
		}
	}
}

func (s *server) seen(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.cmds), func(c string) bool { return !strings.HasPrefix(strings.ToLower(c), prefix) })
}

func connect(t *testing.T, o redisstore.Options) *redisstore.Store {
	t.Helper()
	s, err := redisstore.New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// The connections say who they are as redis-py's client_name, lib_name and lib_version do.
func TestIdentity(t *testing.T) {
	t.Parallel()
	text := func(s string) *string { return &s }
	for _, tc := range []struct {
		o    redisstore.Options
		want []string
	}{
		{redisstore.Options{ClientName: "cn", LibName: text("ln"), LibVersion: text("lv")},
			[]string{"client setname cn", "CLIENT SETINFO LIB-NAME ln", "CLIENT SETINFO LIB-VER lv"}},
		{redisstore.Options{LibName: text(""), LibVersion: text("lv")}, []string{"CLIENT SETINFO LIB-VER lv"}},
	} {
		srv := serve(t, nil)
		tc.o.Addr = srv.Addr().String()
		if err := connect(t, tc.o).Ping(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := srv.seen("client set"); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %q, want %q", tc.o, got, tc.want)
		}
	}
}

// Calls share max_connections connections, wait for one, and fail when none comes free.
func TestMaxConnections(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := serve(t, func(string) bool { <-release; return true })
	s := connect(t, redisstore.Options{Addr: srv.Addr().String(), MaxConnections: 2, PoolTimeout: 100 * time.Millisecond})
	results := make(chan error, 5)
	for range 5 {
		go func() { results <- s.Ping(context.WithoutCancel(t.Context())) }()
	}
	for range 3 {
		if err := <-results; err == nil {
			t.Error("a call found a third connection")
		}
	}
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if srv.conns != 2 {
		t.Errorf("%d connections, want 2", srv.conns)
	}
}

// LiteLLM takes a max_connections go-redis has no room for.
func TestMaxConnectionsHuge(t *testing.T) {
	t.Parallel()
	srv := serve(t, func(string) bool { return true })
	s := connect(t, redisstore.Options{Addr: srv.Addr().String(), MaxConnections: math.MaxInt32 + 1})
	if err := s.Ping(t.Context()); err != nil {
		t.Error(err)
	}
}

// health_check_interval sends a PING before a command on a connection idle for longer, and no PONG
// fails the command.
func TestHealthCheck(t *testing.T) {
	t.Parallel()
	var pings int
	srv := serve(t, func(cmd string) bool {
		if strings.EqualFold(cmd, "ping") {
			pings++
		}
		return pings < 2
	})
	s := connect(t, redisstore.Options{Addr: srv.Addr().String(), HealthCheck: 50 * time.Millisecond})
	set := func() error { return s.SetEX(t.Context(), "k", "v", time.Second) }
	for range 2 { // the second is no later than the interval
		if err := set(); err != nil {
			t.Fatal(err)
		}
	}
	if got := srv.seen("ping"); len(got) != 0 {
		t.Fatalf("%q on a connection in use", got)
	}
	time.Sleep(80 * time.Millisecond)
	if err := set(); err != nil {
		t.Fatal(err)
	}
	if got := srv.seen("ping"); len(got) != 1 {
		t.Errorf("%q, want one PING", got)
	}
	time.Sleep(80 * time.Millisecond)
	if err := set(); err == nil {
		t.Error("the call went through a connection that failed its health check")
	}
	if got := srv.seen("set "); len(got) != 3 {
		t.Errorf("%d SETs, want 3", len(got))
	}
}

// retry_on_timeout repeats a call once when it times out or its connection fails a health check, and
// not when the connection is closed.
func TestRetry(t *testing.T) {
	t.Parallel()
	hang := func(string) bool { time.Sleep(200 * time.Millisecond); return false }
	for _, tc := range []struct {
		name   string
		answer func(string) bool
		retry  bool
		want   int
	}{
		{"timeout", hang, false, 1},
		{"timeout, retried", hang, true, 2},
		{"closed", func(string) bool { return false }, true, 1},
	} {
		srv := serve(t, tc.answer)
		s := connect(t, redisstore.Options{Addr: srv.Addr().String(), Retry: tc.retry, Timeout: 50 * time.Millisecond})
		if err := s.SetEX(t.Context(), "k", "v", time.Second); err == nil {
			t.Error("want an error")
		}
		if got := srv.seen("set "); len(got) != tc.want {
			t.Errorf("%s: %d SETs, want %d", tc.name, len(got), tc.want)
		}
		if _, err := s.IncrMany(t.Context(), map[string]float64{"n": 1}, time.Second); err == nil {
			t.Error("want an error")
		}
		if got := srv.seen("incrbyfloat "); len(got) != tc.want {
			t.Errorf("%s: %d INCRBYFLOATs, want %d", tc.name, len(got), tc.want)
		}
	}
	srv := serve(t, func(cmd string) bool { return !strings.EqualFold(cmd, "ping") })
	s := connect(t, redisstore.Options{Addr: srv.Addr().String(), Retry: true, HealthCheck: 10 * time.Millisecond})
	for range 2 {
		if err := s.SetEX(t.Context(), "k", "v", time.Second); err != nil {
			t.Errorf("after a health check: %v", err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if got := srv.seen("ping"); len(got) != 1 {
		t.Errorf("%d PINGs, want 1", len(got))
	}
}

// Every call fails with Fail, without a connection.
func TestFail(t *testing.T) {
	t.Parallel()
	srv := serve(t, nil)
	reason := errors.New("no such argument")
	s := connect(t, redisstore.Options{Addr: srv.Addr().String(), Fail: reason})
	_, err := s.MGet(t.Context(), []string{"k"})
	if perr := s.Ping(t.Context()); !errors.Is(err, reason) || !errors.Is(perr, reason) || srv.conns != 0 {
		t.Errorf("%v and %v after %d connections", err, perr, srv.conns)
	}
}

// The ssl_* arguments decide what certificate a Redis over TLS may have. LiteLLM gives the same
// answers for a certificate of localhost from a private CA, but for the host's name, which the redis-py
// 5.3.1 of its Docker image does not check by default.
func TestTLSOptions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	ca, caKey := certificate(t, "ca", nil, nil)
	leaf, leafKey := certificate(t, "localhost", ca, caKey)
	der, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	for name, data := range map[string][]byte{
		"ca.crt": caPEM, "s.crt": leafPEM, "s.key": keyPEM,
	} {
		if err := os.MkdirAll(filepath.Dir(path(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path(name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := &server{}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.Raw}, PrivateKey: leafKey}}, MinVersion: tls.VersionTLS12, ClientAuth: tls.RequestClientCert})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go srv.handle(conn)
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	for _, tc := range []struct {
		name string
		host string
		o    *redisstore.TLSOptions
		ok   bool
	}{
		{"default", "localhost", nil, false},
		{"ca", "localhost", &redisstore.TLSOptions{CAFile: path("ca.crt")}, true},
		{"another host", "127.0.0.1", &redisstore.TLSOptions{CAFile: path("ca.crt")}, false},
		{"any host", "127.0.0.1", &redisstore.TLSOptions{CAFile: path("ca.crt"), AnyHost: true}, true},
		{"any host, unknown ca", "127.0.0.1", &redisstore.TLSOptions{AnyHost: true}, false},
		{"any host, no verify", "127.0.0.1", &redisstore.TLSOptions{AnyHost: true, NoVerify: true}, true},
		{"no verify", "127.0.0.1", &redisstore.TLSOptions{NoVerify: true}, true},
		{"ca data", "localhost", &redisstore.TLSOptions{CAData: string(caPEM)}, true},
		{"bad ca data", "localhost", &redisstore.TLSOptions{CAData: "x"}, false},
		{"missing ca", "localhost", &redisstore.TLSOptions{CAFile: path("nope"), NoVerify: true}, false},
		{"client certificate", "localhost", &redisstore.TLSOptions{NoVerify: true, CertFile: path("s.crt"), KeyFile: path("s.key")}, true},
		{"client certificate without key", "localhost", &redisstore.TLSOptions{NoVerify: true, CertFile: path("s.crt")}, true},
		{"missing client certificate", "localhost", &redisstore.TLSOptions{NoVerify: true, CertFile: path("nope"), KeyFile: path("s.key")}, false},
		{"key alone", "localhost", &redisstore.TLSOptions{NoVerify: true, KeyFile: path("s.key")}, true},
		{"min version", "localhost", &redisstore.TLSOptions{NoVerify: true, MinVersion: tls.VersionTLS13}, true},
	} {
		s := connect(t, redisstore.Options{Addr: net.JoinHostPort(tc.host, port), TLS: true, TLSOptions: tc.o, HealthCheck: time.Hour})
		if err := s.Ping(t.Context()); (err == nil) != tc.ok {
			t.Errorf("%s: %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

// certificate is a certificate of name, signed by parent, or its own CA without one.
func certificate(t *testing.T, name string, parent *x509.Certificate, signer *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	if parent == nil {
		tmpl.IsCA, tmpl.BasicConstraintsValid, tmpl.KeyUsage = true, true, x509.KeyUsageCertSign
		parent, signer = tmpl, key
	} else {
		tmpl.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}
