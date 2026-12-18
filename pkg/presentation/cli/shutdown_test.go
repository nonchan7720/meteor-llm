package cli

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"
)

// TestShutdownEndsStuckRequests: a request still running when the grace period ends is cut, and the
// cleanup still gets its own time, not what the shutdown left of it.
func TestShutdownEndsStuckRequests(t *testing.T) {
	defer func(d time.Duration) { shutdownGrace = d }(shutdownGrace)
	shutdownGrace = 100 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done() // a stream that never ends by itself
	})
	var cleanupErr error
	cleanup := func(ctx context.Context) error {
		cleanupErr = ctx.Err()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveListener(ctx, slog.New(slog.DiscardHandler), ln, h, cleanup) }()
	go func() {
		if resp, err := http.Get("http://" + ln.Addr().String()); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the grace period's deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stuck request held the shutdown")
	}
	if cleanupErr != nil {
		t.Errorf("cleanup ran with a done context: %v", cleanupErr)
	}
}

// TestServeCleansUpWhenItCannotListen: the resources made for the server are released when the
// address is taken.
func TestServeCleansUpWhenItCannotListen(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	addr := taken.Addr().(*net.TCPAddr)
	cleaned := false
	o := &options{host: "127.0.0.1", port: addr.Port}
	err = o.serve(context.Background(), slog.New(slog.DiscardHandler), http.NotFoundHandler(), func(context.Context) error {
		cleaned = true
		return nil
	})
	if err == nil || !cleaned {
		t.Errorf("err = %v, cleaned = %v", err, cleaned)
	}
}
