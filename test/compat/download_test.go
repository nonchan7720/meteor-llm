//go:build compat

package compat_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestDownload is what the cost map is got with: a server that is down for a moment does not fail the tests.
func TestDownload(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		statuses []int // of the answers, the last one's for good
		calls    int
		ok       bool
	}{
		"at once":             {[]int{200}, 1, true},
		"after a 503 and 429": {[]int{503, 429, 200}, 3, true},
		"down for good":       {[]int{503}, 5, false},
		"not there":           {[]int{404}, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statuses[min(calls, len(tt.statuses)-1)])
				calls++
				_, _ = w.Write([]byte("map"))
			}))
			defer srv.Close()
			b, err := download(srv.URL, time.Millisecond)
			if (err == nil) != tt.ok || tt.ok && string(b) != "map" {
				t.Errorf("got %q, %v", b, err)
			}
			if calls != tt.calls {
				t.Errorf("asked %d times, want %d", calls, tt.calls)
			}
		})
	}
}
