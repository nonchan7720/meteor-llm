package spend_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend/spendtest"
)

func TestMemory(t *testing.T) {
	t.Parallel()
	spendtest.Contract(t, spend.NewMemory(), "")
}
