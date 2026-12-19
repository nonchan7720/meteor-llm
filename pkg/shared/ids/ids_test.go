package ids_test

import (
	"regexp"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

func TestUUID(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a, b := ids.UUID(), ids.UUID()
	if !re.MatchString(a) || a == b {
		t.Errorf("%q %q", a, b)
	}
}
