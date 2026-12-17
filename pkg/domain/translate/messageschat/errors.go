package messageschat

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// The statuses follow LiteLLM's proxy on the /v1/messages route: a field LiteLLM reads attributes of
// (.get on what should be an object) answers 400; a field it indexes, iterates or measures, a missing
// argument and a value its pydantic models refuse answer 500; LiteLLM's own exceptions keep their status.

// notObject is a request field LiteLLM reads as an object that is another JSON value (400).
func notObject(field string, value any) error {
	return translate.BadRequest(fmt.Sprintf("%s: expected an object, got %s", field, jsonvalue.JSONType(value)))
}

// notObjects is an item of the array field that is not an object (400). raw is the field's value as
// the client sent it: LiteLLM reads the characters of a string, or the keys of an object, as its items.
func notObjects(field string, raw, item any) error {
	return translate.BadRequest(notObjectsMessage(field, raw, item))
}

// notObjectsMessage says what is wrong with the array field whose item is not an object.
func notObjectsMessage(field string, raw, item any) string {
	if _, isArray := raw.([]any); !isArray {
		return fmt.Sprintf("%s: expected an array of objects, got %s", field, jsonvalue.JSONType(raw))
	}
	return fmt.Sprintf("%s: expected an array of objects, got an item that is %s", field, article(item))
}

// invalid is a request field LiteLLM fails on with a status of no exception of its own (500).
func invalid(field, want string, value any) error {
	return translate.ServerError(fmt.Sprintf("%s: expected %s, got %s", field, want, jsonvalue.JSONType(value)))
}

// article is the JSON type of value with its article: "a string", "an object", "null".
func article(value any) string {
	switch t := jsonvalue.JSONType(value); t {
	case "null":
		return t
	case "array", "object":
		return "an " + t
	default:
		return "a " + t
	}
}

// jsonText is value as JSON, for a message.
func jsonText(value any) string {
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(b)
}

// notFound is a 404 (LiteLLM's NotFoundError).
func notFound(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusNotFound, Class: "NotFoundError", Detail: message}
}
