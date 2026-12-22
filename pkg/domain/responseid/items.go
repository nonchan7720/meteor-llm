package responseid

import (
	"context"
	"encoding/hex"
	"maps"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// ItemRetention is how long an item may be referenced after it was given out: as long as OpenAI and Azure
// say they keep a response.
const ItemRetention = 30 * 24 * time.Hour

// Item is an item of a stored response and a caller it was given to. An item may be several callers': a
// cached answer gives each its items.
type Item struct {
	// Hash is a keyed hash of the item's id (HMAC-SHA256, hexadecimal): who reads the records cannot tell the id.
	Hash string
	// Owner is the caller's user id behind "user:", or its key's hash behind "key:", as Owner tells
	// them apart; "" for neither.
	Owner string
	Team  string
	At    time.Time
}

// ItemStore keeps the items.
type ItemStore interface {
	// AddItems stores the items; one stored before starts its time again.
	AddItems(ctx context.Context, items []Item) error
	// Items are the stored items with the hashes, but those from before since.
	Items(ctx context.Context, hashes []string, since time.Time) ([]Item, error)
}

// RecordsItems is whether RecordItems keeps anything.
func (s *Security) RecordsItems() bool { return s.Protects() && s.items != nil }

// RecordItems records that the caller was given the items with the ids: from then on it may reference them.
func (s *Security) RecordItems(ctx context.Context, ids []string, auth hook.UserAPIKeyAuth) error {
	if len(ids) == 0 || !s.RecordsItems() {
		return nil
	}
	owner, now := itemOwner(auth), time.Now().UTC()
	var items []Item
	for _, id := range slices.Compact(slices.Sorted(slices.Values(ids))) {
		items = append(items, Item{Hash: hashItem(s.sealer.itemKeys[0], id), Owner: owner, Team: auth.TeamID, At: now})
	}
	return s.items.AddItems(ctx, items)
}

// AuthorizeItems returns a 403 when one of the items says by its id alone what the caller may not have: when the id
// was given to others alone, or when it is a reference and no one is known to have been given its id. Any other
// error is the store's. others are the ids given to others alone of the items that say it themselves: the items may
// go without them (see WithoutIDs), as a caller sends its own once its key, user or team is another.
func (s *Security) AuthorizeItems(ctx context.Context, items []InputItem, auth hook.UserAPIKeyAuth) (others map[string]bool, err error) {
	if len(items) == 0 || !s.Protects() || auth.UserRole == hook.RoleProxyAdmin {
		return nil, nil
	}
	if s.items == nil {
		if !s.allowUnmanaged && slices.ContainsFunc(items, func(i InputItem) bool { return i.Reference }) {
			return nil, unmanagedItem()
		}
		return nil, nil
	}
	// an item given out before the signing key changed is stored by the hash of the key there was
	idOf := map[string]string{}
	var hashes []string
	for _, i := range items {
		for _, key := range s.sealer.itemKeys {
			h := hashItem(key, i.ID)
			if _, repeated := idOf[h]; !repeated {
				idOf[h], hashes = i.ID, append(hashes, h)
			}
		}
	}
	records, err := s.items.Items(ctx, hashes, time.Now().UTC().Add(-ItemRetention))
	if err != nil {
		return nil, err
	}
	owner := itemOwner(auth)
	verdicts := map[string]error{}
	for _, r := range records {
		id := idOf[r.Hash]
		if verdict, seen := verdicts[id]; !seen || verdict != nil {
			verdicts[id] = r.refusal(owner, auth.TeamID)
		}
	}
	for _, i := range items {
		switch verdict, recorded := verdicts[i.ID]; {
		case !recorded && i.Reference && !s.allowUnmanaged:
			return nil, unmanagedItem()
		case verdict == nil:
		case i.Reference || i.Answers:
			return nil, verdict
		default:
			if others == nil {
				others = map[string]bool{}
			}
			others[i.ID] = true
		}
	}
	return others, nil
}

// WithoutIDs is the input of a Responses request without the ids: a provider can look nothing up by an item that
// has none. An approval request keeps one, which its answer names, but of the proxy's.
func (s *Security) WithoutIDs(input any, ids map[string]bool) any {
	items, _ := input.([]any)
	if len(items) == 0 || len(ids) == 0 {
		return input
	}
	named := func(id any) bool { text, _ := id.(string); return ids[text] }
	renamed := func(id any) string {
		sum := keyed(s.sealer.itemKeys[0][:], approvalRequest+id.(string))
		return "mcpr_" + hex.EncodeToString(sum[:])
	}
	out := slices.Clone(items)
	for i, v := range out {
		item, _ := v.(map[string]any)
		if !named(item["id"]) && !named(item[approvalID]) {
			continue
		}
		item = maps.Clone(item)
		if id := item["id"]; named(id) {
			if delete(item, "id"); item["type"] == approvalRequest {
				item["id"] = renamed(id)
			}
		}
		if id := item[approvalID]; named(id) {
			if delete(item, approvalID); item["type"] == approvalResponse {
				item[approvalID] = renamed(id)
			}
		}
		out[i] = item
	}
	return out
}

// refusal is why the owner and team may not reference the item, as Authorize refuses a response; nil when
// they may.
func (i Item) refusal(owner, team string) error {
	switch {
	case i.Owner == "" && i.Team == "":
		return unownedItem()
	case i.Owner != "" && i.Owner != owner:
		return notOwnedItem("user")
	case i.Team != "" && i.Team != team:
		return notOwnedItem("team")
	}
	return nil
}

// itemOwner is Owner with a user's id told from a key's hash.
func itemOwner(auth hook.UserAPIKeyAuth) string {
	if auth.UserID != "" {
		return "user:" + auth.UserID
	}
	return Owner(auth)
}

func hashItem(key [32]byte, id string) string {
	sum := keyed(key[:], id)
	return hex.EncodeToString(sum[:])
}

// InputItem is an item of a request's input that names one by an id.
type InputItem struct {
	ID string
	// Reference is whether the item stands for the one the provider stored with the id: an item reference,
	// whose type may be left out, or an item that leaves its content out, as OpenAI lets an
	// image_generation_call.
	Reference bool
	// Answers is whether the item answers the approval request with the id, which the input does not have: the
	// provider takes it from what it stored.
	Answers bool
}

// An approval request, its answer, and the field that names the request in the answer and in the call it allowed.
const (
	approvalRequest  = "mcp_approval_request"
	approvalResponse = "mcp_approval_response"
	approvalID       = "approval_request_id"
)

// InputItems are the items of the input of a Responses request that name one by an id. An answer to an approval
// request names the request.
func InputItems(input any) []InputItem {
	items, _ := input.([]any)
	requests := map[string]bool{}
	for _, v := range items {
		if item, _ := v.(map[string]any); item["type"] == approvalRequest && !references(item) {
			id, _ := item["id"].(string)
			requests[id] = true
		}
	}
	var out []InputItem
	for _, v := range items {
		item, _ := v.(map[string]any)
		if id, _ := item["id"].(string); id != "" {
			out = append(out, InputItem{ID: id, Reference: references(item)})
		}
		if id, _ := item[approvalID].(string); id != "" {
			out = append(out, InputItem{ID: id, Answers: item["type"] == approvalResponse && !requests[id]})
		}
	}
	return out
}

// references is whether an item with an id stands for the one stored with that id.
func references(item map[string]any) bool {
	switch item["type"] {
	case "item_reference":
		return true
	case nil, "message":
		return empty(item["content"])
	case "reasoning":
		// OpenAI looks one up that has only a summary, or a text it did not make
		return empty(item["encrypted_content"])
	case "image_generation_call":
		return empty(item["result"])
	case "compaction_trigger":
		// it has no content to leave out
		return false
	}
	for k, v := range item {
		if !slices.Contains(labels, k) && !empty(v) {
			return false
		}
	}
	return true
}

// labels are the fields of an item that are none of its content.
var labels = []string{"type", "id", "status", "role", "phase", "agent", "caller", "created_by"}

func empty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// OutputItems collects the ids of the items a call gives its caller.
type OutputItems struct {
	// Unstored is set when the provider keeps none of them (store: false)
	Unstored bool
	// ids are the ids, and whether each needs to be on record
	ids map[string]bool
}

// Add notes an item. One the provider does not keep needs no record, unless sending it back as it is counts as
// a reference (see InputItem).
func (o *OutputItems) Add(v any) {
	item, _ := v.(map[string]any)
	id, _ := item["id"].(string)
	if id == "" {
		return
	}
	if o.ids == nil {
		o.ids = map[string]bool{}
	}
	o.ids[id] = !o.Unstored || references(item)
}

// Take returns the ids of the items to record, and forgets them.
func (o *OutputItems) Take() []string {
	var ids []string
	for id, record := range o.ids {
		if record {
			ids = append(ids, id)
		}
	}
	o.ids = nil
	return ids
}
