package proxy

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
)

// itemsTimeout bounds the time an answer waits for its items to be recorded, and a call for those of its input
// to be looked up.
const itemsTimeout = 2 * time.Second

// authorizeItems is whether the caller may send the items of a Responses request with the fields, those of
// extra_body's input included. It takes the ids out of them that it may not send but can do without.
func (c *call) authorizeItems(ctx context.Context, fields map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, itemsTimeout)
	defer cancel()
	extra, _ := fields["extra_body"].(map[string]any)
	items := append(responseid.InputItems(fields["input"]), responseid.InputItems(extra["input"])...)
	others, err := c.s.responseIDs.AuthorizeItems(ctx, items, c.req.Auth)
	if err == nil && len(others) > 0 {
		if input, ok := fields["input"]; ok {
			fields["input"] = c.s.responseIDs.WithoutIDs(input, others)
		}
		if input, ok := extra["input"]; ok {
			extra = maps.Clone(extra)
			extra["input"] = c.s.responseIDs.WithoutIDs(input, others)
			fields["extra_body"] = extra
		}
	}
	if _, refused := errors.AsType[*hook.HTTPError](err); err == nil || refused {
		return err
	}
	slog.ErrorContext(ctx, "looking up the owners of the items of an input", "err", err)
	return &hook.HTTPError{StatusCode: http.StatusServiceUnavailable, Class: "HTTPException", Refused: hook.RefusedByHook,
		Detail: "The proxy could not check who owns the items of the input. Try again later."}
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

// giveItems records the items of body, a whole answer, before the caller gets it.
func (c *call) giveItems(ctx context.Context, body map[string]any) {
	if !c.givesItems() {
		return
	}
	c.seeItems(body)
	c.recordItems(ctx)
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

// itemEvents are the events of a stream that have an item, and those that end it, which have them all.
var (
	itemEvents = [][]byte{[]byte(`response.output_item.added`), []byte(`response.output_item.done`), []byte(`mcp_tool_use`)}
	lastEvents = [][]byte{[]byte(`response.completed`), []byte(`response.incomplete`), []byte(`response.failed`), []byte(`message_stop`)}
)

// giveEvent notes the item of an event of a stream, before the caller gets the event, and records those there
// were before the event that ends the stream: a provider stores the items with the response, so none of them can
// be referenced sooner, and an answer costs one write.
func (c *call) giveEvent(ctx context.Context, data []byte) {
	if !c.givesItems() {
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
	case "content_block_start":
		c.seeBlock(ev["content_block"])
	case "message_stop":
		c.recordItems(ctx)
	case "response.output_item.added", "response.output_item.done":
		c.items.Unstored = c.unstored()
		c.items.Add(ev["item"])
	case "response.completed", "response.incomplete", "response.failed":
		response, _ := ev["response"].(map[string]any)
		c.seeItems(response)
		c.recordItems(ctx)
	}
}

// recordItems records the items seen. The answer goes out whether that fails or not: they cannot be referenced
// then.
func (c *call) recordItems(ctx context.Context) {
	ids := c.items.Take()
	if len(ids) == 0 {
		return
	}
	// the client may leave before the answer ends, and ask for it again
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), itemsTimeout)
	defer cancel()
	if err := c.s.responseIDs.RecordItems(ctx, ids, c.req.Auth); err != nil {
		slog.ErrorContext(ctx, "recording the items of a response: they cannot be referenced", "items", len(ids), "err", err)
	}
}
