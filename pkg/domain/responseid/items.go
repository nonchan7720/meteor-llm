package responseid

import (
	"context"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// ItemRetention is how long an item may be referenced after it was given out: as long as OpenAI and Azure
// say they keep a response.
const ItemRetention = 30 * 24 * time.Hour

// Item is an item of a stored response, a container or a file, and a caller it was given to. An item may be several callers': a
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
	// Items are the stored items with the hashes, but those from before since that are no files (see FilePrefix).
	Items(ctx context.Context, hashes []string, since time.Time) ([]Item, error)
}

// RecordsItems is whether RecordItems keeps anything.
func (s *Security) RecordsItems() bool { return s.Protects() && s.items != nil }

// RecordItems records that the caller was given the items with the ids, and the files with those: from then on it
// may name them.
func (s *Security) RecordItems(ctx context.Context, ids, files []string, auth hook.UserAPIKeyAuth) error {
	if len(ids)+len(files) == 0 || !s.RecordsItems() {
		return nil
	}
	owner, now := itemOwner(auth), time.Now().UTC()
	var items []Item
	add := func(ids []string, hash func(key [32]byte, id string) string) {
		for _, id := range slices.Compact(slices.Sorted(slices.Values(ids))) {
			items = append(items, Item{Hash: hash(s.sealer.itemKeys[0], id), Owner: owner, Team: auth.TeamID, At: now})
		}
	}
	add(ids, hashItem)
	add(files, hashFile)
	return s.items.AddItems(ctx, items)
}

// Unrecorded are those of the containers that no record says are the caller's.
func (s *Security) Unrecorded(ctx context.Context, containers []string, auth hook.UserAPIKeyAuth) ([]string, error) {
	if len(containers) == 0 || !s.RecordsItems() {
		return nil, nil
	}
	var n Named
	for _, id := range containers {
		n.Containers = append(n.Containers, Container{ID: id})
	}
	of, err := s.owned(ctx, n, auth)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(containers), func(id string) bool {
		whose, recorded := of(hashItem, id)
		return recorded && whose == own
	}), nil
}

// Verdict is what the caller may send of what its request names (see Named).
type Verdict struct {
	// Items is why it may not send the items: a 403 when one says by its id alone what the caller may not have, as
	// its id was given to others alone, or it is a reference and no one is known to have been given its id. Else
	// Others are the ids given to others alone of the items that say it themselves: they may go without them (see
	// WithoutIDs), as a caller sends its own once its key, user or team is another.
	Items  error
	Others map[string]bool
	// Hidden are the containers of earlier calls in the input that are not the caller's to use (see
	// WithoutContainers).
	Hidden map[string]bool
	// Unproven are the containers and files that go out though no record says they are the caller's.
	Unproven map[string]bool
	// Unrecorded is whether it references an item no record says is the caller's: the provider may go on in the
	// container a call it stands for ran in.
	Unrecorded bool
}

// AuthorizeNamed returns what the caller may send of what its request names, a 403 when it names a container
// that is not known to be its own or a file that was made for others alone, and a 401 when it names a file its key
// has to list and does not. Any other error is the store's.
func (s *Security) AuthorizeNamed(ctx context.Context, n Named, auth hook.UserAPIKeyAuth) (v Verdict, err error) {
	unlisted := s.unlisted(n.Files, auth)
	if n.empty() || !s.Protects() {
		if len(unlisted) > 0 {
			return v, notListedFile(unlisted, auth)
		}
		return v, nil
	}
	unproven := func(id string) {
		if v.Unproven == nil {
			v.Unproven = map[string]bool{}
		}
		v.Unproven[id] = true
	}
	if auth.UserRole == hook.RoleProxyAdmin {
		for _, c := range n.Containers {
			unproven(c.ID)
		}
		for _, id := range n.Files {
			unproven(id)
		}
		v.Unrecorded = slices.ContainsFunc(n.Items, func(i InputItem) bool { return i.Reference })
		return v, nil
	}
	of, err := s.owned(ctx, n, auth)
	if err != nil {
		return v, err
	}
	for _, c := range n.Containers {
		switch whose, recorded := of(hashItem, c.ID); {
		case recorded && whose == own:
		case !recorded && s.allowUnmanaged:
			unproven(c.ID)
		case c.Past:
			if v.Hidden == nil {
				v.Hidden = map[string]bool{}
			}
			v.Hidden[c.ID] = true
		case !recorded:
			return v, unmanagedContainer()
		default:
			return v, notOwnedObject("container", whose)
		}
	}
	unlisted = slices.DeleteFunc(unlisted, func(id string) bool {
		whose, recorded := of(hashFile, id)
		return recorded && whose == own
	})
	if len(unlisted) > 0 {
		return v, notListedFile(unlisted, auth)
	}
	for _, id := range n.Files {
		switch whose, recorded := of(hashFile, id); {
		case recorded && whose == own:
		case !recorded || slices.Contains(auth.Files, id):
			unproven(id)
		default:
			return v, notOwnedObject("file", whose)
		}
	}
	for _, i := range n.Items {
		switch whose, recorded := of(hashItem, i.ID); {
		case !recorded && i.Reference && !s.allowUnmanaged:
			v.Items, v.Others = unmanagedItem(), nil
			return v, nil
		case !recorded:
			v.Unrecorded = v.Unrecorded || i.Reference
		case whose == own:
		case i.Reference:
			v.Items, v.Others = notOwnedItem(whose), nil
			return v, nil
		default:
			if v.Others == nil {
				v.Others = map[string]bool{}
			}
			v.Others[i.ID] = true
		}
	}
	return v, nil
}

// unlisted are the files of a request its caller's key does not list, of a key that may name no others: any does while
// it lists some.
func (s *Security) unlisted(files []string, auth hook.UserAPIKeyAuth) []string {
	if s == nil || !auth.VirtualKey || !s.denyFiles && len(auth.Files) == 0 {
		return nil
	}
	var ids []string
	for _, id := range files {
		if !slices.Contains(auth.Files, id) && !isURL(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// isURL is whether what stands for the id of a file is where a provider is to fetch one, or the file itself. No id of a
// provider's has a ":".
func isURL(id string) bool {
	scheme, rest, _ := strings.Cut(id, ":")
	switch strings.ToLower(scheme) {
	case "http", "https":
		return strings.HasPrefix(rest, "//")
	case "data":
		return strings.Contains(rest, ",")
	}
	return false
}

// own is what owned says of the caller's.
const own = ""

// owned looks up what n names. The function it returns says whether there is a record of an id, by the hash of its
// kind, and who else it was given to if not to the caller: a user, a team, or no one with an identity.
func (s *Security) owned(ctx context.Context, n Named, auth hook.UserAPIKeyAuth) (func(hash func([32]byte, string) string, id string) (whose string, recorded bool), error) {
	if s.items == nil {
		return func(func([32]byte, string) string, string) (string, bool) { return own, false }, nil
	}
	var hashes []string
	add := func(hash func([32]byte, string) string, id string) {
		// what was given out before the signing key changed is stored by the hash of the key there was
		for _, key := range s.sealer.itemKeys {
			hashes = append(hashes, hash(key, id))
		}
	}
	for _, i := range n.Items {
		add(hashItem, i.ID)
	}
	for _, c := range n.Containers {
		add(hashItem, c.ID)
	}
	for _, id := range n.Files {
		add(hashFile, id)
	}
	slices.Sort(hashes)
	records, err := s.items.Items(ctx, slices.Compact(hashes), time.Now().UTC().Add(-ItemRetention))
	if err != nil {
		return nil, err
	}
	owner := itemOwner(auth)
	given := map[string]string{}
	for _, r := range records {
		if whose, seen := given[r.Hash]; !seen || whose != own {
			given[r.Hash] = r.whose(owner, auth.TeamID)
		}
	}
	return func(hash func([32]byte, string) string, id string) (whose string, recorded bool) {
		for _, key := range s.sealer.itemKeys {
			if w, ok := given[hash(key, id)]; ok {
				if whose, recorded = w, true; w == own {
					break
				}
			}
		}
		return whose, recorded
	}, nil
}

// WithoutIDs is the input of a Responses request without the ids: a provider can look nothing up by an item that
// has none. An item of a type that must have one gets one of the proxy's, as does an approval request, which its
// answer names.
func (s *Security) WithoutIDs(input any, ids map[string]bool) any {
	items, _ := input.([]any)
	if len(items) == 0 || len(ids) == 0 {
		return input
	}
	named := func(id any) bool { text, _ := id.(string); return ids[text] }
	renamed := func(id any) string {
		text := id.(string)
		// the provider checks the prefix, which tells the type
		prefix, _, _ := strings.Cut(text, "_")
		return prefix + "_" + s.standIn(approvalRequest+text)
	}
	out := slices.Clone(items)
	for i, v := range out {
		item, _ := v.(map[string]any)
		if !named(item["id"]) && !named(item[approvalID]) {
			continue
		}
		item = maps.Clone(item)
		if id := item["id"]; named(id) {
			delete(item, "id")
			if kind, _ := item["type"].(string); slices.Contains(identified, kind) {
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

// identified are the types of the items OpenAI's API takes with an id only. A message and a reasoning are not among
// them, whatever its schema says: it takes them without, and a reasoning's encrypted content with no id but its own.
var identified = []string{approvalRequest, "mcp_call", "mcp_list_tools", "code_interpreter_call", "file_search_call", "web_search_call",
	"computer_call", "image_generation_call", "local_shell_call", "local_shell_call_output", "program", "program_output"}

// standIn is what follows the prefix of an id of the proxy's in place of another: always the same for the same, and
// short enough for the 64 characters a provider takes an id of.
func (s *Security) standIn(of string) string {
	sum := keyed(s.sealer.itemKeys[0][:], of)
	return hex.EncodeToString(sum[:16])
}

// noOne is whose an item is that callers with no identity were given.
const noOne = "no one"

// whose is whom the item is refused the owner and team for, as Authorize refuses a response; own when it is theirs.
func (i Item) whose(owner, team string) string {
	switch {
	case i.Owner == "" && i.Team == "":
		return noOne
	case i.Owner != "" && i.Owner != owner:
		return "user"
	case i.Team != "" && i.Team != team:
		return "team"
	}
	return own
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

// FilePrefix begins the hash of a file's id: a file is there until it is deleted, so its record is kept for good.
const FilePrefix = "f:"

func hashFile(key [32]byte, id string) string {
	h := hashItem(key, FilePrefix+id)
	return FilePrefix + h[len(FilePrefix):]
}

// InputItem is an item of a request's input that names one by an id.
type InputItem struct {
	ID string
	// Reference is whether the item stands for the one the provider stored with the id: an item reference,
	// whose type may be left out, or an item that leaves its content out, as OpenAI lets an
	// image_generation_call. So does the answer to an approval request the input does not have.
	Reference bool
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
			out = append(out, InputItem{ID: id, Reference: item["type"] == approvalResponse && !requests[id]})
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

// Output collects the ids of what a call gives its caller.
type Output struct {
	// Unstored is set when the provider keeps none of the items (store: false)
	Unstored bool
	// ids are the ids of items, and whether each needs to be on record; containers and files are theirs
	ids, containers, files map[string]bool
	// in are the containers an item names
	in map[string][]string
}

// Add notes an item. One the provider does not keep needs no record, unless sending it back as it is counts as
// a reference (see InputItem).
func (o *Output) Add(v any) {
	item, _ := v.(map[string]any)
	if id, _ := item["id"].(string); id != "" {
		o.note(&o.ids, id, !o.Unstored || references(item))
		var m Made
		if m.MadeBy(item); len(m.Containers) > 0 {
			if o.in == nil {
				o.in = map[string][]string{}
			}
			o.in[id] = m.Containers
		}
	}
}

// AddMade notes the containers and files, but those the request named itself without proof that they are its
// caller's: the call made none of these.
func (o *Output) AddMade(m Made, unproven map[string]bool) {
	for _, id := range m.Containers {
		o.note(&o.containers, id, !unproven[id])
	}
	for _, id := range m.Files {
		o.note(&o.files, id, !unproven[id])
	}
}

func (o *Output) note(ids *map[string]bool, id string, record bool) {
	if *ids == nil {
		*ids = map[string]bool{}
	}
	(*ids)[id] = record
}

// Containers are the ids of the containers to record.
func (o *Output) Containers() (ids []string) {
	for id, record := range o.containers {
		if record {
			ids = append(ids, id)
		}
	}
	return ids
}

// Without has the containers, and the items that name one of them, not recorded: who references the item of a call goes
// on in its container.
func (o *Output) Without(containers func(id string) bool) {
	for id := range o.containers {
		if containers(id) {
			o.containers[id] = false
		}
	}
	for id, in := range o.in {
		if slices.ContainsFunc(in, containers) {
			o.ids[id] = false
		}
	}
}

// Clone is what o has collected, apart from it.
func (o Output) Clone() Output {
	o.ids, o.containers, o.files, o.in = maps.Clone(o.ids), maps.Clone(o.containers), maps.Clone(o.files), maps.Clone(o.in)
	return o
}

// Take returns the ids to record, those of containers and files apart, and forgets them.
func (o *Output) Take() (ids, containers, files []string) {
	take := func(from map[string]bool) (ids []string) {
		for id, record := range from {
			if record {
				ids = append(ids, id)
			}
		}
		return ids
	}
	ids, containers, files = take(o.ids), take(o.containers), take(o.files)
	o.ids, o.containers, o.files, o.in = nil, nil, nil, nil
	return ids, containers, files
}
