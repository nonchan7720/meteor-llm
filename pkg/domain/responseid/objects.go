package responseid

import (
	"maps"
	"slices"
	"strings"
)

// Named is what a request names by the ids a provider gave it.
type Named struct {
	Items      []InputItem
	Containers []Container
	// Files are those the provider is to read, or to put into a container.
	Files []string
}

// Without is n without the ids.
func (n Named) Without(ids map[string]bool) Named {
	if len(ids) == 0 {
		return n
	}
	n.Items = slices.DeleteFunc(slices.Clone(n.Items), func(i InputItem) bool { return ids[i.ID] })
	n.Containers = slices.DeleteFunc(slices.Clone(n.Containers), func(c Container) bool { return ids[c.ID] })
	n.Files = slices.DeleteFunc(slices.Clone(n.Files), func(id string) bool { return ids[id] })
	return n
}

func (n Named) empty() bool { return len(n.Items)+len(n.Containers)+len(n.Files) == 0 }

// Container is a container a request names.
type Container struct {
	ID string
	// Past is whether a call of the input names it, that ran in it before. A provider runs the next one there while
	// the container lives, else in a new one.
	Past bool
}

// Objects are the containers and files the fields of a request, of whichever API, name anywhere, those of extra_body
// included. What the provider does not look up is none of them: a model's or a client's own data, and what an
// earlier answer cites or resulted in.
func Objects(fields map[string]any) (n Named) {
	n.see(fields, request)
	return n
}

// place is where in a request a value stands, for what its fields mean.
type place int

const (
	inside place = iota
	request
	extraBody
	// inputItems are those of the request, or its extra_body: WithoutContainers reaches the containers of the calls
	// among them, and of their environment
	inputItems
	pastEnvironment
	prompt
	// variables are a prompt's, whose names are the client's
	variables
	messages
	// blocks are the content of a message
	blocks
	// ranCode is the content of a block with the result of a code execution, and madeFiles that of the result
	ranCode
	madeFiles
)

// ownData are the fields of a request that hold data of a model's or a client's, schemas, or what an earlier answer
// cites or resulted in.
var ownData = map[string]bool{
	"metadata": true, "litellm_metadata": true, "client_metadata": true, "guardrails": true, "headers": true, "extra_headers": true, "extra_query": true,
	"parameters": true, "input_schema": true, "output_schema": true, "schema": true, "json_schema": true, "response_schema": true, "input_examples": true,
	"arguments": true, "annotations": true, "citations": true, "results": true, "outputs": true,
}

// field is where the value of the field k of an object of the type (kind) at the place stands. hidden is whether it is
// what no provider looks up. A client writes the types and may write any of them anywhere, where a provider reads the
// object for its place alone: a type hides a field only at the one place where the object is of that type.
func (at place) field(k, kind string) (below place, hidden bool) {
	top := at == request || at == extraBody
	switch {
	case at == variables:
		return inside, false
	case ownData[k]:
		return inside, true
	case at == request && (k == "fallbacks" || k == "context_window_fallbacks" || k == "content_policy_fallbacks"):
		// parameters of other requests, which the router makes
		return inside, true
	case at == request && k == "extra_body":
		return extraBody, false
	case top && k == "prompt":
		return prompt, false
	case at == prompt && k == "variables":
		return variables, false
	case top && k == "messages":
		return messages, false
	case at == messages && k == "content":
		return blocks, false
	case at == blocks && k == "input":
		return inside, kind == "tool_use" || kind == "server_tool_use" || kind == "mcp_tool_use"
	case at == blocks && k == "content" && (kind == "code_execution_tool_result" || kind == "bash_code_execution_tool_result"):
		return ranCode, false
	case at == ranCode && k == "content":
		return madeFiles, false
	case at == madeFiles && k == "file_id":
		// a history is sent back with its files, on record or not: a caller's key may be another now
		return inside, kind == "code_execution_output" || kind == "bash_code_execution_output"
	}
	return inside, false
}

// element is where the elements of a list at the place stand.
func (at place) element(e any) place {
	switch at {
	case inputItems, messages, blocks, madeFiles:
		if _, nested := e.([]any); !nested {
			return at
		}
	}
	return inside
}

// see notes what v names, which stands at the place.
func (n *Named) see(v any, at place) {
	if list, ok := v.([]any); ok {
		for _, e := range list {
			n.see(e, at.element(e))
		}
		return
	}
	object, _ := v.(map[string]any)
	kind, _ := object["type"].(string)
	call := at == inputItems && isCall(kind)
	for k, e := range object {
		text, isText := e.(string)
		below, hidden := at.field(k, kind)
		switch {
		case at == variables:
			n.see(e, below)
		case hidden:
		case k == "container_id", k == "container" && isText:
			n.container(text, call || at == pastEnvironment)
		case k == "container":
			c, _ := e.(map[string]any)
			id, _ := c["id"].(string)
			n.container(id, false)
			n.see(e, inside)
		case k == "file_id":
			if text != "" {
				n.Files = append(n.Files, text)
			}
		case k == "file_ids":
			ids, _ := e.([]any)
			for _, id := range ids {
				if id, _ := id.(string); id != "" {
					n.Files = append(n.Files, id)
				}
			}
		case k == "input" && (at == request || at == extraBody):
			if _, list := e.([]any); list {
				n.see(e, inputItems)
			} else {
				// WithoutContainers takes nothing out of it
				n.see(e, inside)
			}
		case k == environment && call:
			n.see(e, pastEnvironment)
		default:
			n.see(e, below)
		}
	}
}

// environment is the field of a shell call with the container it ran in.
const environment = "environment"

func isCall(kind string) bool {
	return strings.HasSuffix(kind, "_call") || strings.HasSuffix(kind, "_call_output")
}

func (n *Named) container(id string, past bool) {
	if id != "" {
		n.Containers = append(n.Containers, Container{ID: id, Past: past})
	}
}

// StandIn is the id of the proxy's for the container.
func (s *Security) StandIn(container string) string {
	return "cntr_" + s.standIn("container"+container)
}

// WithoutContainers is the input of a Responses request with an id of the proxy's for each of the containers its
// calls name: a call needs one, and a provider finds nothing by it.
func (s *Security) WithoutContainers(input any, ids map[string]bool) any {
	items, _ := input.([]any)
	if len(items) == 0 || len(ids) == 0 {
		return input
	}
	without := func(v map[string]any) map[string]any {
		for _, k := range []string{"container_id", "container"} {
			id, isText := v[k].(string)
			if !isText || !ids[id] {
				continue
			}
			v = maps.Clone(v)
			v[k] = s.StandIn(id)
		}
		return v
	}
	out := slices.Clone(items)
	for i, v := range out {
		item, _ := v.(map[string]any)
		if kind, _ := item["type"].(string); !isCall(kind) {
			continue
		}
		item = without(item)
		if env, ok := item[environment].(map[string]any); ok {
			item = maps.Clone(item)
			item[environment] = without(env)
		}
		out[i] = item
	}
	return out
}

// Made is what an answer says its call made, or used.
type Made struct{ Containers, Files []string }

// MadeByRead is what of m the call that made the stored response made, which another call reads: a container its tools
// name by the id was the caller's to name, not made, and only a background response, or one with a container the
// provider picks, tells of one that was not recorded when it was made.
func (m Made) MadeByRead(response map[string]any) Made {
	tools := map[string]any{"tools": response["tools"]}
	if response["background"] != true && !picksContainer(tools) {
		return Made{Files: m.Files}
	}
	var named []string
	for _, c := range Objects(tools).Containers {
		named = append(named, c.ID)
	}
	m.Containers = slices.DeleteFunc(slices.Clone(m.Containers), func(id string) bool { return slices.Contains(named, id) })
	return m
}

// picksContainer is whether tools, of a Responses answer, have a container the provider picks.
func picksContainer(v any) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, picksContainer)
	case map[string]any:
		for k, e := range v {
			object, _ := e.(map[string]any)
			if k == "container" && object["type"] == "auto" || k == environment && object["type"] == "container_auto" || k == "tools" && picksContainer(e) {
				return true
			}
		}
	}
	return false
}

// MadeBy adds what a part of an answer names: an item of a Responses answer's output, a Messages answer or its
// message_delta, or a block of its content.
func (m *Made) MadeBy(v any) {
	part, _ := v.(map[string]any)
	add := func(ids *[]string, id any) {
		if id, _ := id.(string); id != "" {
			*ids = append(*ids, id)
		}
	}
	container, _ := part["container"].(map[string]any)
	add(&m.Containers, container["id"])
	add(&m.Containers, part["container_id"])
	env, _ := part[environment].(map[string]any)
	add(&m.Containers, env["container_id"])
	blocks, _ := part["content"].([]any)
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		notes, _ := block["annotations"].([]any)
		for _, a := range notes {
			note, _ := a.(map[string]any)
			add(&m.Containers, note["container_id"])
		}
	}
	if kind, _ := part["type"].(string); strings.HasSuffix(kind, "code_execution_tool_result") {
		result, _ := part["content"].(map[string]any)
		outputs, _ := result["content"].([]any)
		for _, o := range outputs {
			output, _ := o.(map[string]any)
			add(&m.Files, output["file_id"])
		}
	}
}
