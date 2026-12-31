package responseid

import (
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// VectorStores decides which vector stores of the providers a request may name, by the list of its caller's key
// (LiteLLM's object_permission.vector_stores).
type VectorStores struct {
	// Open lets a key without a list name any (general_settings.vector_store_deny_by_default: false).
	Open bool
}

// Authorize refuses the fields of a request, or of a fallback of it, that name a store the caller's key does not list,
// wherever they do. drops is whether the call is sent without the parameters its provider does not take. The stores in
// given are not asked for. data is for a request whose other fields are data of the client's: only those LiteLLM reads
// are looked at.
func (p VectorStores) Authorize(fields map[string]any, auth hook.UserAPIKeyAuth, drops, data bool, given map[string]bool) error {
	switch {
	case !auth.VirtualKey && auth.UserRole != hook.RoleProxyAdmin:
		// there are no keys
		return nil
	case p.Open && len(auth.VectorStores) == 0:
		return nil
	}
	n := storeIDs{lax: p.Open, given: given}
	n.malformed = !n.read(fields[storesField]) && (!p.Open || !drops)
	n.readKnown(fields)
	if !data {
		n.walk(fields, request)
	}
	switch {
	case n.malformed:
		return malformedStores()
	case !auth.VirtualKey || len(n.ids) == 0:
		return nil
	case len(auth.VectorStores) == 0:
		return storeDenied("Key not allowed to access vector store. Tried to access %s. "+
			"vector_store_deny_by_default is enabled and the key has no vector store grants", n.ids[0])
	}
	for _, id := range n.ids {
		if !slices.Contains(auth.VectorStores, id) {
			listed := make([]any, len(auth.VectorStores))
			for i, s := range auth.VectorStores {
				listed[i] = s
			}
			return storeDenied("User not allowed to access vector store. Tried to access %s. Only allowed to access %s", id, pytext.Repr(listed))
		}
	}
	return nil
}

func storeDenied(format string, args ...any) error {
	return &hook.ProxyError{StatusCode: http.StatusUnauthorized, Message: fmt.Sprintf(format, args...),
		Type: "key_vector_store_access_denied", Param: "vector_store"}
}

func malformedStores() error {
	return &hook.ProxyError{StatusCode: http.StatusBadRequest, Message: "vector_store_ids must be a list of strings",
		Type: "invalid_request_error", Param: storesField}
}

const (
	storesField = "vector_store_ids"
	storeField  = "vector_store_id"
)

// storeIDs are the vector stores a request names.
type storeIDs struct {
	ids []string
	// lax reads a string as one id, and passes over what else is no list of strings below the request's own field
	lax       bool
	given     map[string]bool
	malformed bool
}

func (n *storeIDs) add(id string) {
	if !n.given[id] {
		n.ids = append(n.ids, id)
	}
}

func (n *storeIDs) readNested(v any) {
	n.malformed = !n.read(v) && !n.lax || n.malformed
}

// read notes the ids v lists, and is whether v is null or a list of strings (or a string, when lax).
func (n *storeIDs) read(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		if n.lax {
			n.add(v)
		}
		return n.lax || n.given[v]
	case []any:
		ok := true
		for _, e := range v {
			id, isText := e.(string)
			if ok = ok && isText; isText {
				n.add(id)
			}
		}
		return ok
	}
	return false
}

// readKnown notes the stores in the fields LiteLLM reads, in its order: the error of a refusal names the first.
func (n *storeIDs) readKnown(fields map[string]any) {
	tools, _ := fields["tools"].([]any)
	input, _ := fields["input"].([]any)
	for _, v := range input {
		if item, _ := v.(map[string]any); item["type"] == "additional_tools" {
			more, _ := item["tools"].([]any)
			tools = append(slices.Clip(tools), more...)
		}
	}
	for _, v := range tools {
		tool, _ := v.(map[string]any)
		n.readNested(tool[storesField])
	}
	retrieval, _ := fields["retrieval_config"].(map[string]any)
	if id, _ := retrieval[storeField].(string); id != "" {
		n.add(id)
	}
}

// walk notes the stores v names, which stands at the place, but for a model's or a client's own data: a provider, or
// the gateway it is, may read them where LiteLLM does not.
func (n *storeIDs) walk(v any, at place) {
	if list, ok := v.([]any); ok {
		for _, e := range list {
			n.walk(e, at.element(e))
		}
		return
	}
	object, _ := v.(map[string]any)
	kind, _ := object["type"].(string)
	for _, k := range slices.Sorted(maps.Keys(object)) {
		e := object[k]
		below, hidden := at.field(k, kind)
		switch {
		case at == variables:
			n.walk(e, below)
		case hidden:
		case k == storesField:
			if at != request {
				n.readNested(e)
			}
		case k == storeField:
			if id, _ := e.(string); id != "" {
				n.add(id)
			}
		default:
			n.walk(e, below)
		}
	}
}
