package llm_test

import (
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// TestReadTimeout: stream_timeout replaces timeout for a live stream only.
func TestReadTimeout(t *testing.T) {
	t.Parallel()
	d := llm.Deployment{Timeout: 10 * time.Second}
	if got := d.ReadTimeout(true); got != 10*time.Second {
		t.Errorf("stream without stream_timeout: %s", got)
	}
	d.StreamTimeout = 2 * time.Second
	if got := d.ReadTimeout(true); got != 2*time.Second {
		t.Errorf("stream: %s", got)
	}
	if got := d.ReadTimeout(false); got != 10*time.Second {
		t.Errorf("not a stream: %s", got)
	}
}
