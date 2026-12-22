package responseid

import (
	"context"
	"encoding/hex"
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

// AuthorizeItems returns a 403 when the caller may not reference one of the items with the ids: when it was
// given to others alone, or no one is known to have been given it. Any other error is the store's.
func (s *Security) AuthorizeItems(ctx context.Context, ids []string, auth hook.UserAPIKeyAuth) error {
	if len(ids) == 0 || !s.Protects() || auth.UserRole == hook.RoleProxyAdmin {
		return nil
	}
	if s.items == nil {
		if s.allowUnmanaged {
			return nil
		}
		return unmanagedItem()
	}
	// an item given out before the signing key changed is stored by the hash of the key there was
	idOf := map[string]string{}
	var hashes []string
	for _, id := range ids {
		for _, key := range s.sealer.itemKeys {
			h := hashItem(key, id)
			if _, repeated := idOf[h]; !repeated {
				idOf[h], hashes = id, append(hashes, h)
			}
		}
	}
	items, err := s.items.Items(ctx, hashes, time.Now().UTC().Add(-ItemRetention))
	if err != nil {
		return err
	}
	owner := itemOwner(auth)
	verdicts := map[string]error{}
	for _, it := range items {
		id := idOf[it.Hash]
		if verdict, seen := verdicts[id]; !seen || verdict != nil {
			verdicts[id] = it.refusal(owner, auth.TeamID)
		}
	}
	for _, id := range ids {
		verdict, recorded := verdicts[id]
		if !recorded && !s.allowUnmanaged {
			return unmanagedItem()
		}
		if verdict != nil {
			return verdict
		}
	}
	return nil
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

// ItemReferences are the ids of the items the input of a Responses request takes from what the provider
// stored: the item references, whose type may be left out, and the items that name themselves by an id and
// leave their content out, as OpenAI lets an image_generation_call.
func ItemReferences(input any) []string {
	items, _ := input.([]any)
	var ids []string
	for _, v := range items {
		item, _ := v.(map[string]any)
		if id, _ := item["id"].(string); id != "" && references(item) {
			ids = append(ids, id)
		}
	}
	return ids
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
// a reference (see ItemReferences).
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
