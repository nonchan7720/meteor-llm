package spend

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The metadata of a virtual key that binds the scopes of its calls.
const (
	// MetadataScopes is an object of cost keys and their values: every call of the key counts against
	// these scopes, whatever its headers say.
	MetadataScopes = "cost_scopes"
	// MetadataHeaderKeys lists the cost keys a call of the key may name in its headers; absent, it may
	// name any key it is not bound to.
	MetadataHeaderKeys = "cost_header_keys"
)

// Binding is what a virtual key fixes of the scopes its calls count against.
type Binding struct {
	// Scopes are counted by every call of the key.
	Scopes []Scope
	// HeaderKeys are the keys a call may name in its headers besides; nil for any.
	HeaderKeys []string
}

// ForbiddenError is a call whose headers name a scope its key may not count against.
type ForbiddenError struct{ Message string }

func (e *ForbiddenError) Error() string { return e.Message }

// BindingOf reads the binding of a key from its metadata: none when it has neither field.
func BindingOf(metadata map[string]any) (Binding, error) {
	var b Binding
	if raw, ok := metadata[MetadataScopes]; ok && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			return Binding{}, fmt.Errorf("metadata.%s must be an object of cost keys and values", MetadataScopes)
		}
		for k, v := range m {
			value, ok := v.(string)
			k = strings.ToLower(k)
			switch err := ValidKey(k); {
			case err != nil:
				return Binding{}, fmt.Errorf("metadata.%s: %w", MetadataScopes, err)
			case !ok || value == "":
				return Binding{}, fmt.Errorf("metadata.%s.%s must be a non-empty string", MetadataScopes, k)
			case utf8.RuneCountInString(value) > MaxLength:
				return Binding{}, fmt.Errorf("metadata.%s.%s is longer than %d characters", MetadataScopes, k, MaxLength)
			}
			b.Scopes = append(b.Scopes, Scope{Key: k, Value: value})
		}
		slices.SortFunc(b.Scopes, func(a, c Scope) int { return strings.Compare(a.Key, c.Key) })
	}
	if raw, ok := metadata[MetadataHeaderKeys]; ok && raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return Binding{}, fmt.Errorf("metadata.%s must be a list of cost keys", MetadataHeaderKeys)
		}
		b.HeaderKeys = []string{}
		for _, v := range list {
			k, _ := v.(string)
			k = strings.ToLower(k)
			if err := ValidKey(k); err != nil {
				return Binding{}, fmt.Errorf("metadata.%s: %w", MetadataHeaderKeys, err)
			}
			b.HeaderKeys = append(b.HeaderKeys, k)
		}
	}
	return b, nil
}

// Apply is the scopes a call counts against: the key's, then those its headers name (named) that the
// key lets it name. A header that names a bound key with another value, or a key the binding does
// not list, is a *ForbiddenError.
func (b Binding) Apply(named []Scope) ([]Scope, error) {
	out := slices.Clone(b.Scopes)
	for _, s := range named {
		if i := slices.IndexFunc(b.Scopes, func(bound Scope) bool { return bound.Key == s.Key }); i >= 0 {
			if b.Scopes[i].Value != s.Value {
				return nil, &ForbiddenError{Message: fmt.Sprintf("this key counts its calls against %s, not %s", b.Scopes[i], s)}
			}
			continue
		}
		if b.HeaderKeys != nil && !slices.Contains(b.HeaderKeys, s.Key) {
			return nil, &ForbiddenError{Message: fmt.Sprintf("this key may not name the cost key %q", s.Key)}
		}
		out = append(out, s)
	}
	return out, nil
}
