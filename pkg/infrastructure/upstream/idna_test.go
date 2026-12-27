package upstream

import (
	"encoding/json"
	"os"
	"testing"
)

// TestEncodeHostGolden: hosts that are not ASCII, encoded as httpx's encode_host does in LiteLLM's
// image (idna.encode(host.lower())), or refused (testdata/gen/idna.py).
func TestEncodeHostGolden(t *testing.T) {
	b, err := os.ReadFile("testdata/idna_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Cases []struct {
			Host    string  `json:"host"`
			Encoded *string `json:"encoded"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Cases) < 1000 {
		t.Fatalf("testdata/idna_golden.json has %d cases", len(golden.Cases))
	}
	refused, snowman := 0, false
	for _, c := range golden.Cases {
		got, err := encodeHost(c.Host)
		switch {
		case c.Encoded == nil && err == nil:
			t.Errorf("%+q: encoded %q, want refused", c.Host, got)
		case c.Encoded != nil && err != nil:
			t.Errorf("%+q: %v, want %q", c.Host, err, *c.Encoded)
		case c.Encoded != nil && got != *c.Encoded:
			t.Errorf("%+q: %q, want %q", c.Host, got, *c.Encoded)
		}
		if c.Encoded == nil {
			refused++
		}
		snowman = snowman || c.Host == "\u2603.com" && c.Encoded == nil
	}
	if !snowman || refused == len(golden.Cases) || refused == 0 {
		t.Errorf("the golden lacks its cases: %d refused, U+2603 refused %v", refused, snowman)
	}
}
