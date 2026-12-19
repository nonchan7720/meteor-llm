package handler_test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey"
	"github.com/nonchan7720/meteor-llm/pkg/domain/apikey/apikeytest"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend/spendtest"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/handler"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/costadmin"
)

func newCostsEnv(t *testing.T) (*keysEnv, *spend.Memory, *spend.Tracker) {
	t.Helper()
	keys := apikeytest.New(apikey.Key{Token: apikey.Hash("sk-user-key-0001"), UserID: "alice-user"})
	repo := spend.NewMemory()
	tracker := spend.NewTracker(repo, spend.WithFlushInterval(time.Hour), spend.WithLogger(slog.New(slog.DiscardHandler)))
	t.Cleanup(func() { _ = tracker.Close(context.Background()) })
	mux := http.NewServeMux()
	handler.NewCosts(auth.New([]string{"sk-master"}, keys), costadmin.New(repo, tracker)).Register(mux)
	return &keysEnv{mux: mux}, repo, tracker
}

func TestCostRoutes(t *testing.T) {
	t.Parallel()
	e, repo, tracker := newCostsEnv(t)
	ctx := t.Context()

	code, l := e.do(t, "sk-master", "POST", "/cost/limit/set", `{"key":"project","max_budget":10,"budget_duration":"30d"}`)
	if code != 200 || l["key"] != "project" || l["value"] != nil || l["max_budget"] != 10.0 || l["budget_duration"] != "30d" {
		t.Fatalf("set default %d %v", code, l)
	}
	code, l = e.do(t, "sk-master", "POST", "/cost/limit/set", `{"key":"project","value":"a","max_budget":1}`)
	if code != 200 || l["value"] != "a" || l["budget_duration"] != nil {
		t.Fatalf("set %d %v", code, l)
	}
	code, list := e.do(t, "sk-master", "GET", "/cost/limit/list?key=project", "")
	if code != 200 || list["total_count"] != 2.0 || len(list["limits"].([]any)) != 2 {
		t.Fatalf("list limits %d %v", code, list)
	}

	// the proxy's spend, once written
	scope := spend.Scope{Key: "project", Value: "a"}
	tracker.Record(spendtest.Call(1.5, scope))
	if err := tracker.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tracker.Check(ctx, []spend.Scope{scope}); err == nil {
		t.Fatal("1.5 of 1 let through")
	}
	code, info := e.do(t, "sk-master", "GET", "/cost/spend/info?key=project&value=a", "")
	if code != 200 || info["spend"] != 1.5 || info["max_budget"] != 1.0 || info["remaining_budget"] != 0.0 {
		t.Fatalf("info %d %v", code, info)
	}
	code, info = e.do(t, "sk-master", "GET", "/cost/spend/info?key=project&value=never", "")
	if code != 200 || info["spend"] != 0.0 || info["max_budget"] != 10.0 || info["remaining_budget"] != 10.0 {
		t.Fatalf("info of no spend %d %v", code, info)
	}
	code, list = e.do(t, "sk-master", "GET", "/cost/spend/list", "")
	if code != 200 || list["total_count"] != 1.0 {
		t.Fatalf("list spends %d %v", code, list)
	}

	// raising the budget lets the scope through at once
	if code, _ := e.do(t, "sk-master", "POST", "/cost/limit/set", `{"key":"project","value":"a","max_budget":5}`); code != 200 {
		t.Fatal(code)
	}
	if err := tracker.Check(ctx, []spend.Scope{scope}); err != nil {
		t.Fatalf("raised budget: %v", err)
	}
	code, info = e.do(t, "sk-master", "POST", "/cost/spend/reset", `{"key":"project","value":"a"}`)
	if code != 200 || info["spend"] != 0.0 {
		t.Fatalf("reset %d %v", code, info)
	}
	if s, _ := repo.Spends(ctx, []spend.Scope{scope}); len(s) != 1 || s[0].Amount != 0 {
		t.Fatalf("reset spend %+v", s)
	}
	if code, _ := e.do(t, "sk-master", "POST", "/cost/limit/delete", `{"key":"project","value":"a"}`); code != 200 {
		t.Fatal(code)
	}
	if code, out := e.do(t, "sk-master", "POST", "/cost/limit/delete", `{"key":"project","value":"a"}`); code != 404 {
		t.Fatalf("deleted twice %d %v", code, out)
	}
}

func TestCostRoutesRefuse(t *testing.T) {
	t.Parallel()
	e, _, _ := newCostsEnv(t)
	for _, tc := range []struct {
		key, method, target, body string
		code                      int
	}{
		{"sk-user-key-0001", "GET", "/cost/limit/list", "", 401},
		{"sk-nope", "GET", "/cost/limit/list", "", 401},
		{"sk-master", "POST", "/cost/limit/set", `{"key":"project"}`, 400},
		{"sk-master", "POST", "/cost/limit/set", `{"key":"Project","max_budget":1}`, 400},
		{"sk-master", "POST", "/cost/limit/set", `{"key":"project","max_budget":-1}`, 400},
		{"sk-master", "POST", "/cost/limit/set", `{"key":"project","max_budget":1,"budget_duration":"soon"}`, 400},
		{"sk-master", "POST", "/cost/limit/set", `{"key":"project","max_budget":1,"models":[]}`, 400},
		{"sk-master", "GET", "/cost/spend/info?key=project", "", 400},
		{"sk-master", "GET", "/cost/spend/list?size=1000", "", 400},
		{"sk-master", "POST", "/cost/spend/reset", `{"key":"project","value":"none"}`, 404},
	} {
		if code, out := e.do(t, tc.key, tc.method, tc.target, tc.body); code != tc.code || errorMessage(out) == "" {
			t.Errorf("%s %s %s: %d %v, want %d", tc.method, tc.target, tc.body, code, out, tc.code)
		}
	}
}
