package handler

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/presentation/apierror"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/auth"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/costadmin"
)

// maxCostBody bounds the body of a /cost route.
const maxCostBody = 1 << 20

// Costs serves meteor-llm's cost routes: the budgets of the cost keys clients name, and their spends.
// Only the master key may use them.
type Costs struct {
	auth    *auth.Authenticator
	service *costadmin.Service
}

// NewCosts returns the handler of the cost routes.
func NewCosts(a *auth.Authenticator, s *costadmin.Service) *Costs {
	return &Costs{auth: a, service: s}
}

// Register adds the routes to mux.
func (h *Costs) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /cost/limit/set", h.route(h.setLimit))
	mux.HandleFunc("POST /cost/limit/delete", h.route(h.deleteLimit))
	mux.HandleFunc("GET /cost/limit/list", h.route(h.listLimits))
	mux.HandleFunc("GET /cost/spend/info", h.route(h.spendInfo))
	mux.HandleFunc("GET /cost/spend/list", h.route(h.listSpends))
	mux.HandleFunc("POST /cost/spend/reset", h.route(h.resetSpend))
}

func (h *Costs) route(route func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, err := h.auth.Authenticate(r.Context(), KeyCredential(r))
		if err == nil && who.UserRole != hook.RoleProxyAdmin {
			err = apierror.Unauthorized(fmt.Sprintf("Authentication Error, Only proxy admin can manage cost limits. Route=%s. Your role=%s",
				r.URL.Path, cmp.Or(who.UserRole, "unknown")))
		}
		if err == nil {
			err = route(w, r)
		}
		if err != nil {
			apierror.WriteOpenAI(w, err)
		}
	}
}

// costBody is the body of a /cost route.
type costBody struct {
	Key            string   `json:"key"`
	Value          string   `json:"value"`
	MaxBudget      *float64 `json:"max_budget"`
	BudgetDuration *string  `json:"budget_duration"`
}

func readCostBody(w http.ResponseWriter, r *http.Request) (costBody, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCostBody))
	if err != nil {
		return costBody{}, costBadRequest("reading the body: " + err.Error())
	}
	var b costBody
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		return costBody{}, costBadRequest("the body is not a cost request: " + err.Error())
	}
	return b, nil
}

func costBadRequest(message string) error {
	return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "bad_request_error", Message: message}
}

func (h *Costs) setLimit(w http.ResponseWriter, r *http.Request) error {
	b, err := readCostBody(w, r)
	if err != nil {
		return err
	}
	if b.MaxBudget == nil {
		return costBadRequest("max_budget is required")
	}
	l, err := h.service.SetLimit(r.Context(), costadmin.SetLimitInput{
		Key: b.Key, Value: b.Value, MaxBudget: *b.MaxBudget, BudgetDuration: deref(b.BudgetDuration),
	})
	if err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, limitJSON(l))
	return nil
}

func (h *Costs) deleteLimit(w http.ResponseWriter, r *http.Request) error {
	b, err := readCostBody(w, r)
	if err != nil {
		return err
	}
	if err := h.service.DeleteLimit(r.Context(), b.Key, b.Value); err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{"deleted": map[string]any{"key": b.Key, "value": nullable(b.Value)}})
	return nil
}

func (h *Costs) listLimits(w http.ResponseWriter, r *http.Request) error {
	in, err := readCostList(r)
	if err != nil {
		return err
	}
	p, err := h.service.ListLimits(r.Context(), in)
	if err != nil {
		return err
	}
	rows := make([]any, len(p.Rows))
	for i, l := range p.Rows {
		rows[i] = limitJSON(l)
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{
		"limits": rows, "total_count": p.TotalCount, "current_page": p.CurrentPage, "total_pages": p.TotalPages,
	})
	return nil
}

func (h *Costs) spendInfo(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	i, err := h.service.SpendInfo(r.Context(), q.Get("key"), q.Get("value"))
	if err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, spendJSON(i))
	return nil
}

func (h *Costs) listSpends(w http.ResponseWriter, r *http.Request) error {
	in, err := readCostList(r)
	if err != nil {
		return err
	}
	p, err := h.service.ListSpends(r.Context(), in)
	if err != nil {
		return err
	}
	rows := make([]any, len(p.Rows))
	for i, s := range p.Rows {
		rows[i] = spendJSON(s)
	}
	apierror.WriteJSON(w, http.StatusOK, map[string]any{
		"spends": rows, "total_count": p.TotalCount, "current_page": p.CurrentPage, "total_pages": p.TotalPages,
	})
	return nil
}

func (h *Costs) resetSpend(w http.ResponseWriter, r *http.Request) error {
	b, err := readCostBody(w, r)
	if err != nil {
		return err
	}
	if err := h.service.ResetSpend(r.Context(), b.Key, b.Value); err != nil {
		return err
	}
	i, err := h.service.SpendInfo(r.Context(), b.Key, b.Value)
	if err != nil {
		return err
	}
	apierror.WriteJSON(w, http.StatusOK, spendJSON(i))
	return nil
}

// readCostList reads the query of a list: key, value, page (from 1) and size (1 to 100, default 50).
func readCostList(r *http.Request) (costadmin.ListInput, error) {
	q := r.URL.Query()
	e := &validationError{}
	in := costadmin.ListInput{Key: q.Get("key"), Value: q.Get("value"), Page: 1, Size: 50}
	queryInt(e, q, "page", &in.Page, 1, 0)
	queryInt(e, q, "size", &in.Size, 1, 100)
	if err := e.orNil(); err != nil {
		return in, costBadRequest(err.Error())
	}
	return in, nil
}

func limitJSON(l spend.Limit) map[string]any {
	return map[string]any{
		"key": l.Key, "value": nullable(l.Value), "max_budget": l.MaxBudget,
		"budget_duration": nullable(l.BudgetDuration),
		"created_at":      l.CreatedAt.UTC().Format(time.RFC3339Nano), "updated_at": l.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func spendJSON(i costadmin.SpendInfo) map[string]any {
	out := map[string]any{
		"key": i.Scope.Key, "value": i.Scope.Value, "spend": i.Spend, "reset_at": nil,
		"max_budget": nil, "budget_duration": nil, "remaining_budget": i.Remaining(),
	}
	if i.ResetAt != nil {
		out["reset_at"] = i.ResetAt.UTC().Format(time.RFC3339Nano)
	}
	if i.Limit != nil {
		out["max_budget"] = i.Limit.MaxBudget
		out["budget_duration"] = nullable(i.Limit.BudgetDuration)
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
