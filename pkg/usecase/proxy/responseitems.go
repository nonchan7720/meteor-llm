package proxy

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

// itemsTimeout bounds the time an answer waits for its items to be recorded, and a call for those of its input
// to be looked up.
const itemsTimeout = 2 * time.Second

// authorizeNamed is whether the caller may send what a request with the fields names (see responseid.Named), what
// extra_body names included. It takes the ids out of them that it may not send but can do without. items is why it
// may not send the items of a Responses request. The ids in given are not looked at. Nor is a System One call: what it
// has is data of the client's alone, which nothing is looked up by.
func (c *call) authorizeNamed(ctx context.Context, fields map[string]any, responses bool, given map[string]bool) (items, err error) {
	if c.in.CallType == hook.CallTypeSystemOne {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, itemsTimeout)
	defer cancel()
	s := c.s.responseIDs
	extra, _ := fields["extra_body"].(map[string]any)
	named := responseid.Objects(fields)
	// the check of what is sent finds what the first one wrote
	named.Containers = slices.DeleteFunc(named.Containers, func(n responseid.Container) bool { return n.Past && c.standIns[n.ID] })
	if responses {
		named.Items = append(responseid.InputItems(fields["input"]), responseid.InputItems(extra["input"])...)
	}
	named = named.Without(given)
	v, err := s.AuthorizeNamed(ctx, named, c.req.Auth)
	if isRefusal(err) {
		return nil, err
	}
	if err != nil {
		slog.ErrorContext(ctx, "looking up the owners of what a request names", "err", err)
		return nil, &hook.HTTPError{StatusCode: http.StatusServiceUnavailable, Class: "HTTPException", Refused: hook.RefusedByHook,
			Detail: "The proxy could not check who owns what the request names. Try again later."}
	}
	for id := range v.Hidden {
		if c.standIns == nil {
			c.standIns = map[string]bool{}
		}
		c.standIns[s.StandIn(id)] = true
	}
	if len(v.Others)+len(v.Hidden) > 0 {
		without := func(input any) any { return s.WithoutContainers(s.WithoutIDs(input, v.Others), v.Hidden) }
		if input, ok := fields["input"]; ok {
			fields["input"] = without(input)
		}
		if input, ok := extra["input"]; ok {
			extra = maps.Clone(extra)
			extra["input"] = without(input)
			fields["extra_body"] = extra
		}
	}
	c.add(notes{unproven: v.Unproven, unprovenHistory: v.Unrecorded,
		namesUnproven: slices.ContainsFunc(named.Containers, func(n responseid.Container) bool { return v.Unproven[n.ID] })})
	return v.Items, nil
}

// isRefusal is whether err refuses what a caller names, and is no failure to look it up.
func isRefusal(err error) bool {
	_, forbidden := errors.AsType[*hook.HTTPError](err)
	_, notListed := errors.AsType[*hook.ProxyError](err)
	return forbidden || notListed
}

// mayGet is whether the caller may be given an answer another call got: it may not when the answer names a container
// it could not use, or a file made for others. The call is sent to a provider then, for what is its own. Without the
// security of the ids nothing is recorded, and the answer may be anyone's. The operators' containers are no other
// caller's: whoever makes the call runs in them.
func (c *call) mayGet(ctx context.Context, body map[string]any, operators []string) bool {
	made := c.madeBy(body)
	made.Containers = slices.DeleteFunc(made.Containers, func(id string) bool {
		theirs := slices.Contains(operators, id)
		if theirs {
			c.add(notes{unproven: map[string]bool{id: true}, unprovenHistory: true})
		}
		return theirs
	})
	if !c.s.responseIDs.Protects() || len(made.Containers)+len(made.Files) == 0 {
		return true
	}
	named := responseid.Named{Files: made.Files}
	for _, id := range made.Containers {
		named.Containers = append(named.Containers, responseid.Container{ID: id})
	}
	ctx, cancel := context.WithTimeout(ctx, itemsTimeout)
	defer cancel()
	v, err := c.s.responseIDs.AuthorizeNamed(ctx, named, c.req.Auth)
	if err != nil && !isRefusal(err) {
		slog.WarnContext(ctx, "looking up the owner of a container of a cached answer", "err", err)
	}
	if err != nil {
		return false
	}
	for _, id := range made.Containers {
		if v.Unproven[id] {
			// no record of whose the answer is
			c.add(notes{unproven: map[string]bool{id: true}, unprovenHistory: true})
		}
	}
	return true
}

// madeBy is what a whole answer says its call made.
func (c *call) madeBy(body map[string]any) (m responseid.Made) {
	parts := "output"
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		parts = "content"
		m.MadeBy(map[string]any{"container": body["container"]})
	}
	list, _ := body[parts].([]any)
	for _, part := range list {
		m.MadeBy(part)
	}
	return m
}

// givesMade is whether the containers and files of the call's answer are ones it made: a cached answer's are not,
// nor those of the input a caller sent.
func (c *call) givesMade() bool {
	switch c.in.CallType {
	case hook.CallTypeResponses, hook.CallTypeAnthropicMessages:
		return !c.cache.hit && c.s.responseIDs.RecordsItems()
	case hook.CallTypeGetResponses, hook.CallTypeCancelResponses:
		return c.s.responseIDs.RecordsItems()
	}
	return false
}

// givesItems is whether the items of the call's answer are ones its provider may have stored.
func (c *call) givesItems() bool {
	switch c.in.CallType {
	case hook.CallTypeResponses:
		// which deployment a cached answer is of is not known
		return (c.cache.hit || c.deployment.StoresResponses()) && c.s.responseIDs.RecordsItems()
	case hook.CallTypeAnthropicMessages:
		// the MCP calls of a Responses deployment's answer
		return (c.cache.hit || c.bridge != nil && c.deployment.StoresResponses()) && c.s.responseIDs.RecordsItems()
	case hook.CallTypeGetResponses, hook.CallTypeCancelResponses:
		// what the caller sent has the ids it was sent with: the answer of input_items makes none its own
		return c.s.responseIDs.RecordsItems()
	}
	return false
}

// giveItems records the items, containers and files of body, a whole answer, before the caller gets it.
func (c *call) giveItems(ctx context.Context, body map[string]any) {
	c.seeAnswer(body)
	c.recordItems(ctx)
}

func (c *call) seeAnswer(body map[string]any) {
	if c.givesItems() {
		c.seeItems(body)
	}
	if c.givesMade() {
		made := c.madeBy(body)
		if c.reads() {
			made = made.MadeByRead(body)
		}
		c.items.AddMade(made, c.unproven)
	}
}

// reads is whether the call gives what another made.
func (c *call) reads() bool {
	return c.in.CallType == hook.CallTypeGetResponses || c.in.CallType == hook.CallTypeCancelResponses
}

// seeMade notes the containers and files of a part of the answer.
func (c *call) seeMade(part any) {
	// what a read gives is told by the whole response alone (see responseid.Made.MadeByRead)
	if c.givesMade() && !c.reads() {
		var m responseid.Made
		m.MadeBy(part)
		c.items.AddMade(m, c.unproven)
	}
}

func (c *call) seeItems(response map[string]any) {
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		content, _ := response["content"].([]any)
		for _, block := range content {
			c.seeBlock(block)
		}
		return
	}
	c.items.Unstored = c.unstored()
	output, _ := response["output"].([]any)
	for _, item := range output {
		c.items.Add(item)
	}
}

// seeBlock notes the item a block of a Messages answer was translated from, when the block has its id.
func (c *call) seeBlock(v any) {
	if block, _ := v.(map[string]any); block["type"] == "mcp_tool_use" {
		c.items.Add(block)
	}
}

// unstored is whether the call asks its provider not to store the answer.
func (c *call) unstored() bool {
	if c.req.Body == nil {
		return false
	}
	store := c.req.Body["store"]
	if extra, _ := c.req.Body["extra_body"].(map[string]any); extra["store"] != nil {
		store = extra["store"]
	}
	return store == false
}

// itemEvents are the events of a stream that have an item, a container or a file, and those that end it, which have
// all that is stored.
var (
	itemEvents = [][]byte{[]byte(`response.output_item.added`), []byte(`response.output_item.done`), []byte(`mcp_tool_use`),
		[]byte(`code_execution_tool_result`), []byte(`"container"`)}
	lastEvents = [][]byte{[]byte(`response.completed`), []byte(`response.incomplete`), []byte(`response.failed`), []byte(`message_stop`)}
)

// giveEvent notes what an event of a stream gives its caller, before it gets the event, and records what there was
// before the event that ends the stream: a provider stores the items with the response, so none of them can be
// referenced sooner, and an answer costs one write.
func (c *call) giveEvent(ctx context.Context, data []byte) {
	items := c.givesItems()
	if !items && !c.givesMade() {
		return
	}
	names := func(events [][]byte) bool {
		for _, e := range events {
			if bytes.Contains(data, e) {
				return true
			}
		}
		return false
	}
	if !names(itemEvents) && !names(lastEvents) {
		return
	}
	ev, _ := decodeBody(data)
	switch ev["type"] {
	case "message_start":
		c.seeMade(ev["message"])
	case "content_block_start":
		if items {
			c.seeBlock(ev["content_block"])
		}
		c.seeMade(ev["content_block"])
	case "message_delta":
		c.seeMade(ev["delta"])
	case "message_stop":
		c.recordItems(ctx)
	case "response.output_item.added", "response.output_item.done":
		if items {
			c.items.Unstored = c.unstored()
			c.items.Add(ev["item"])
		}
		c.seeMade(ev["item"])
	case "response.completed", "response.incomplete", "response.failed":
		response, _ := ev["response"].(map[string]any)
		c.seeAnswer(response)
		c.recordItems(ctx)
	}
}

// recordItems records what was seen for the caller, or for whom the response it reads was made: another who may read it,
// a team-mate or the admin, does not own what it has. An unproven response that is read may be another's altogether, so
// nothing it has is recorded. The answer goes out whether that fails or not: it cannot be named then.
func (c *call) recordItems(ctx context.Context) {
	defer c.items.Take()
	whose := c.req.Auth
	if c.reads() {
		if c.addressed.Unproven || c.addressed.Maker == (responseid.Maker{}) {
			return
		}
		whose = c.addressed.Maker.Auth()
	}
	// the client may leave before the answer ends, and ask for it again
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), itemsTimeout)
	defer cancel()
	var others []string
	if c.unprovenHistory {
		// the call may have run in a container of the history's
		made := c.items.Containers()
		var err error
		if others, err = c.s.responseIDs.Unrecorded(ctx, made, whose); err != nil {
			slog.ErrorContext(ctx, "looking up the containers of an answer: they cannot be named", "containers", len(made), "err", err)
			others = made
		}
	}
	c.items.Without(func(id string) bool { return c.unproven[id] || slices.Contains(others, id) })
	ids, containers, files := c.items.Take()
	ids = append(ids, containers...)
	if len(ids)+len(files) == 0 {
		return
	}
	if err := c.s.responseIDs.RecordItems(ctx, ids, files, whose); err != nil {
		slog.ErrorContext(ctx, "recording what an answer gave its caller: it cannot be named", "items", len(ids), "files", len(files), "err", err)
	}
}
