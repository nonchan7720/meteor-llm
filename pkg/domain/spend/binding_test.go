package spend_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

func TestBindingOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		metadata map[string]any
		want     spend.Binding
		invalid  string
	}{
		{name: "none", metadata: map[string]any{"env": "prod"}},
		{name: "null fields", metadata: map[string]any{spend.MetadataScopes: nil, spend.MetadataHeaderKeys: nil}},
		{name: "scopes", metadata: map[string]any{spend.MetadataScopes: map[string]any{"Team": "t1", "project": "a"}},
			want: spend.Binding{Scopes: []spend.Scope{{Key: "project", Value: "a"}, {Key: "team", Value: "t1"}}}},
		{name: "header keys", metadata: map[string]any{spend.MetadataHeaderKeys: []any{"Session"}},
			want: spend.Binding{HeaderKeys: []string{"session"}}},
		// an empty list lets the call name no key
		{name: "no header keys", metadata: map[string]any{spend.MetadataHeaderKeys: []any{}},
			want: spend.Binding{HeaderKeys: []string{}}},
		{name: "scopes not an object", metadata: map[string]any{spend.MetadataScopes: "a"}, invalid: "must be an object"},
		{name: "value not a string", metadata: map[string]any{spend.MetadataScopes: map[string]any{"team": 1}}, invalid: "non-empty string"},
		{name: "empty value", metadata: map[string]any{spend.MetadataScopes: map[string]any{"team": ""}}, invalid: "non-empty string"},
		{name: "long value", metadata: map[string]any{spend.MetadataScopes: map[string]any{"team": strings.Repeat("v", spend.MaxLength+1)}}, invalid: "longer than"},
		{name: "bad key", metadata: map[string]any{spend.MetadataScopes: map[string]any{"a b": "v"}}, invalid: spend.MetadataScopes},
		{name: "header keys not a list", metadata: map[string]any{spend.MetadataHeaderKeys: "session"}, invalid: "must be a list"},
		{name: "header key not a string", metadata: map[string]any{spend.MetadataHeaderKeys: []any{1}}, invalid: spend.MetadataHeaderKeys},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := spend.BindingOf(tc.metadata)
			if tc.invalid != "" {
				if err == nil || !strings.Contains(err.Error(), tc.invalid) {
					t.Fatalf("err = %v, want one with %q", err, tc.invalid)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestBindingApply(t *testing.T) {
	t.Parallel()
	team := spend.Scope{Key: "team", Value: "t1"}
	session := spend.Scope{Key: "session", Value: "s1"}
	project := spend.Scope{Key: "project", Value: "a"}
	bound := spend.Binding{Scopes: []spend.Scope{team}}
	only := spend.Binding{Scopes: []spend.Scope{team}, HeaderKeys: []string{"session"}}
	for _, tc := range []struct {
		name    string
		b       spend.Binding
		named   []spend.Scope
		want    []spend.Scope
		refused bool
	}{
		{name: "unbound", named: []spend.Scope{session}, want: []spend.Scope{session}},
		{name: "unbound, nothing named"},
		{name: "bound, nothing named", b: bound, want: []spend.Scope{team}},
		{name: "bound and named", b: bound, named: []spend.Scope{session, project}, want: []spend.Scope{team, session, project}},
		// naming the bound scope itself changes nothing
		{name: "bound scope named", b: bound, named: []spend.Scope{team}, want: []spend.Scope{team}},
		{name: "bound key, another value", b: bound, named: []spend.Scope{{Key: "team", Value: "t2"}}, refused: true},
		{name: "listed key", b: only, named: []spend.Scope{session}, want: []spend.Scope{team, session}},
		{name: "unlisted key", b: only, named: []spend.Scope{project}, refused: true},
		{name: "no key listed", b: spend.Binding{HeaderKeys: []string{}}, named: []spend.Scope{session}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.b.Apply(tc.named)
			if tc.refused {
				if _, ok := errors.AsType[*spend.ForbiddenError](err); !ok {
					t.Fatalf("err = %v, want a ForbiddenError", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) || (len(got) > 0 && !reflect.DeepEqual(got, tc.want)) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
