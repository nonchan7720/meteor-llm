package responseid

import (
	"encoding/base64"
	"strings"
	"testing"
)

// An id is cut at the next "resp_" when it is read, so none is encrypted to text with one in it.
func TestSealHoldsNoPrefix(t *testing.T) {
	t.Parallel()
	for _, gcm := range []bool{false, true} {
		s := newSealer([]string{"key"}, gcm)
		drawn := 0
		s.random = func(nonce []byte) {
			// the first two nonces, which start the text, are read "resp_"
			if drawn++; drawn <= 2 {
				raw, err := base64.URLEncoding.DecodeString("resp_AAA")
				if err != nil {
					t.Error(err)
				}
				copy(nonce, raw)
				return
			}
			nonce[0] = byte(drawn)
		}
		sealed := s.seal("text", gcm)
		if drawn != 3 || strings.Contains(sealed, idPrefix) {
			t.Errorf("sealed %q with nonce %d", sealed, drawn)
		}
		if text, own, ok := s.open(sealed); !ok || own != gcm || text != "text" {
			t.Errorf("open = %q, %v", text, ok)
		}
	}
}
