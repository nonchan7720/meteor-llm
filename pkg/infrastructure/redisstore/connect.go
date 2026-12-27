package redisstore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
)

// TLSOptions are redis-py's ssl_* arguments. The zero value verifies the certificate and that it is of
// the host, as the current redis-py does; the 5.3.1 of LiteLLM's Docker image checks the host only when
// ssl_check_hostname asks for it, which meteor-llm does not follow: any server with a certificate of a
// trusted CA would pass for the Redis. The files are read for each connection, so one that is
// missing or wrong fails the calls, not the start, and a renewed certificate is used.
type TLSOptions struct {
	// NoVerify takes any certificate (ssl_cert_reqs: none); AnyHost one of a trusted CA for any host
	// (ssl_check_hostname: false).
	NoVerify bool
	AnyHost  bool
	// CAFile and CAData (PEM) are trusted on top of the system's certificates.
	CAFile string
	CAData string
	// CertFile and KeyFile are the client's certificate, used when both are given.
	CertFile string
	KeyFile  string
	// MinVersion is the oldest TLS version; 0 is TLS 1.2.
	MinVersion uint16
}

// config is the configuration of a connection to host.
func (o *TLSOptions) config(host string) (*tls.Config, error) {
	if o == nil {
		o = &TLSOptions{}
	}
	c := &tls.Config{
		ServerName: host,
		MinVersion: max(tls.VersionTLS12, o.MinVersion), // OpenSSL's default security level has none older either
		// only as the config asks: for AnyHost, VerifyConnection below verifies the chain instead
		InsecureSkipVerify: o.NoVerify || o.AnyHost, //nolint:gosec // see above
	}
	if o.CertFile != "" && o.KeyFile != "" {
		pair, err := tls.LoadX509KeyPair(o.CertFile, o.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("redis: client certificate: %w", err)
		}
		c.Certificates = []tls.Certificate{pair}
	}
	if o.CAFile != "" || o.CAData != "" {
		roots, err := o.roots()
		if err != nil {
			return nil, err
		}
		c.RootCAs = roots
	}
	if o.AnyHost && !o.NoVerify {
		roots := c.RootCAs
		c.VerifyConnection = func(s tls.ConnectionState) error {
			between := x509.NewCertPool()
			for _, cert := range s.PeerCertificates[1:] {
				between.AddCert(cert)
			}
			_, err := s.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: between})
			return err
		}
	}
	return c, nil
}

// roots are the system's certificates and the ones o names.
func (o *TLSOptions) roots() (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("redis: system certificates: %w", err)
	}
	add := func(name string, data []byte) error {
		if block, _ := pem.Decode(data); block == nil || !pool.AppendCertsFromPEM(data) {
			return fmt.Errorf("redis: %s holds no certificate", name)
		}
		return nil
	}
	if o.CAFile != "" {
		data, err := os.ReadFile(o.CAFile)
		if err != nil {
			return nil, fmt.Errorf("redis: ssl_ca_certs: %w", err)
		}
		if err := add("ssl_ca_certs", data); err != nil {
			return nil, err
		}
	}
	if o.CAData != "" {
		if err := add("ssl_ca_data", []byte(o.CAData)); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

// dial makes ro connect as redis-py does: its keep-alive, TLS and health checks.
func dial(ro *redis.Options, o Options) {
	d := net.Dialer{KeepAlive: -1}
	if o.KeepAlive {
		d.KeepAliveConfig = net.KeepAliveConfig{Enable: true, Idle: -1, Interval: -1, Count: -1}
	}
	over := o.TLS || ro.TLSConfig != nil // or a rediss:// URL
	timeout, check := ro.ReadTimeout, o.HealthCheck
	ro.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var conn net.Conn
		var err error
		if over {
			host, _, _ := net.SplitHostPort(addr)
			c, cerr := o.TLSOptions.config(host)
			if cerr != nil {
				return nil, cerr
			}
			conn, err = (&tls.Dialer{NetDialer: &d, Config: c}).DialContext(ctx, network, addr)
		} else {
			conn, err = d.DialContext(ctx, network, addr)
		}
		if err != nil || check == 0 {
			return conn, err
		}
		checked := &checkedConn{Conn: conn, every: check, timeout: timeout, last: time.Now()}
		if raw, ok := conn.(syscall.Conn); ok {
			return &checkedRawConn{checkedConn: checked, raw: raw}, nil
		}
		return checked, nil
	}
}

// checkedConn sends a PING before a command on a connection that read nothing for longer than every
// (redis-py's health_check_interval), and fails the command with errHealth when the answer is no PONG.
type checkedConn struct {
	net.Conn
	every   time.Duration
	timeout time.Duration
	last    time.Time
	// waiting is a command sent, or part of one, whose answer is not read yet.
	waiting bool
}

func (c *checkedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.last, c.waiting = time.Now(), false
	return n, err
}

func (c *checkedConn) Write(b []byte) (int, error) {
	if !c.waiting && time.Since(c.last) > c.every {
		if err := c.ping(); err != nil {
			return 0, err
		}
	}
	c.waiting = true
	return c.Conn.Write(b)
}

// errHealth is a connection that did not answer a health check.
var errHealth = errors.New("redis: health check failed")

func (c *checkedConn) ping() error {
	const ping, pong = "*1\r\n$4\r\nPING\r\n", "+PONG\r\n"
	if _, err := io.WriteString(c.Conn, ping); err != nil {
		return fmt.Errorf("%w: %w", errHealth, err)
	}
	if err := c.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return fmt.Errorf("%w: %w", errHealth, err)
	}
	answer := make([]byte, len(pong))
	if _, err := io.ReadFull(c.Conn, answer); err != nil {
		return fmt.Errorf("%w: %w", errHealth, err)
	}
	if string(answer) != pong {
		return errHealth
	}
	c.last = time.Now()
	return nil
}

// checkedRawConn is a checkedConn whose socket go-redis looks at to tell a closed connection.
type checkedRawConn struct {
	*checkedConn
	raw syscall.Conn
}

func (c *checkedRawConn) SyscallConn() (syscall.RawConn, error) { return c.raw.SyscallConn() }

// identify sets what the connections say of the library.
func identify(ro *redis.Options, o Options) {
	if o.LibName == nil && o.LibVersion == nil {
		return // go-redis's own
	}
	ro.DisableIdentity = true
	name, version := "go-redis", redis.Version()
	if o.LibName != nil {
		name = *o.LibName
	}
	if o.LibVersion != nil {
		version = *o.LibVersion
	}
	ro.OnConnect = func(ctx context.Context, conn *redis.Conn) error {
		for _, info := range [][2]string{{"LIB-NAME", name}, {"LIB-VER", version}} {
			if info[1] == "" {
				continue
			}
			// what Redis answers does not matter (an older one knows no SETINFO)
			err := conn.Do(ctx, "CLIENT", "SETINFO", info[0], info[1]).Err()
			if _, answered := errors.AsType[redis.Error](err); err != nil && !answered {
				return err
			}
		}
		return nil
	}
}

// retryHook repeats what timed out once (redis-py's Retry(NoBackoff(), 1)).
type retryHook struct{}

func (retryHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (retryHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if !retryable(ctx, err) {
			return err
		}
		cmd.SetErr(nil)
		return next(ctx, cmd)
	}
}

func (retryHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := next(ctx, cmds)
		if !retryable(ctx, err) {
			return err
		}
		for _, cmd := range cmds {
			cmd.SetErr(nil)
		}
		return next(ctx, cmds)
	}
}

// retryable is an error redis-py's retry_on_timeout tries again after: a timeout, or a health check
// that failed for any reason; not a pool with no connection free.
func retryable(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, redis.ErrPoolTimeout) {
		return false
	}
	timeout, ok := errors.AsType[net.Error](err)
	return errors.Is(err, errHealth) || ok && timeout.Timeout()
}
