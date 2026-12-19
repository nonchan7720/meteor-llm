package keystore_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend/spendtest"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/keystore"
)

func TestCostStore(t *testing.T) {
	for _, url := range storeURLs(t) {
		driver, _, _ := keystore.DSN(url)
		t.Run(driver, func(t *testing.T) {
			// a server database outlives the test: keys of its own
			spendtest.Contract(t, openStore(t, url), fmt.Sprintf("t%d_", time.Now().UnixNano()))
		})
	}
}
