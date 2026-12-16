package converse_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
)

// TestMapError replays testdata/golden/errors.json (testdata/gen/errors.py).
func TestMapError(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden/errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
		Want    struct {
			Class   string `json:"class"`
			Status  int    `json:"status"`
			Message string `json:"message"`
		} `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		status, class, message := converse.MapError(c.Status, c.Message)
		if status != c.Want.Status || class != c.Want.Class || message != c.Want.Message {
			t.Errorf("MapError(%d, %q) = %d %s %q, want %d %s %q", c.Status, c.Message, status, class, message,
				c.Want.Status, c.Want.Class, c.Want.Message)
		}
	}
}
