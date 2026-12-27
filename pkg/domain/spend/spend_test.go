package spend_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

func TestScopes(t *testing.T) {
	t.Parallel()
	hs := spend.DefaultHeaders()
	const token = "sk-Probe0123456789abcdef"
	for _, tc := range []struct {
		name    string
		header  http.Header
		want    []spend.Scope
		invalid string
	}{
		{name: "none", header: http.Header{}},
		{name: "keys and values", header: http.Header{
			"X-Meteor-Cost-Keys":    {"Project, session,,project", "team"},
			"X-Meteor-Cost-Project": {" proj-A "},
			"X-Meteor-Cost-Session": {"s-123"},
			"X-Meteor-Cost-Team":    {"t"},
		}, want: []spend.Scope{{"project", "proj-A"}, {"session", "s-123"}, {"team", "t"}}},
		{name: "a key without its value", header: http.Header{
			"X-Meteor-Cost-Keys": {"project"},
		}, invalid: "the request has no x-meteor-cost-project header"},
		{name: "a key no header names", header: http.Header{
			"X-Meteor-Cost-Keys": {"pro ject"},
		}, invalid: "may only have"},
		{name: "the keys header", header: http.Header{
			"X-Meteor-Cost-Keys": {"keys"},
		}, invalid: "names the header of the keys itself"},
		{name: "a value too long", header: http.Header{
			"X-Meteor-Cost-Keys": {"project"}, "X-Meteor-Cost-Project": {strings.Repeat("x", spend.MaxLength+1)},
		}, invalid: "longer than"},
		{name: "a credential as a value", header: http.Header{
			"X-Meteor-Cost-Keys": {"project"}, "X-Meteor-Cost-Project": {token},
		}, invalid: "x-meteor-cost-project holds what looks like a credential"},
		{name: "a credential as a key", header: http.Header{
			"X-Meteor-Cost-Keys": {"project, " + token}, "X-Meteor-Cost-Project": {"p"},
		}, invalid: "x-meteor-cost-keys holds what looks like a credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hs.Scopes(tc.header)
			if tc.invalid != "" {
				var ie *spend.InvalidError
				if !errors.As(err, &ie) || !strings.Contains(err.Error(), tc.invalid) {
					t.Fatalf("err = %v, want %q", err, tc.invalid)
				}
				if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(token)) {
					t.Errorf("the error repeats the credential: %v", err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("scopes %v %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestSpendCurrent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	s := spend.Spend{Amount: 2, ResetAt: &reset}
	if s.Current(now) != 2 || s.Current(reset) != 0 {
		t.Errorf("current %v / %v", s.Current(now), s.Current(reset))
	}
	if r := spend.NextReset(now, "1d"); r == nil || !r.Equal(now.AddDate(0, 0, 1)) {
		t.Errorf("next reset %v", r)
	}
	if spend.NextReset(now, "") != nil || spend.ValidDuration("soon") == nil || spend.ValidDuration("30d") != nil {
		t.Error("durations")
	}
}
