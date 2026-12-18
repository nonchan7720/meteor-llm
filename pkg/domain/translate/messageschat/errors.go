package messageschat

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The statuses follow LiteLLM's proxy on the /v1/messages route: a field LiteLLM reads attributes of
// (.get on what should be an object) answers 400; a field it indexes, iterates or measures, a missing
// argument and a value its pydantic models refuse answer 500; LiteLLM's own exceptions keep their status.

// mcNotObject is a request field LiteLLM reads as an object that is another JSON value (400).
func mcNotObject(field string, value any) error {
	return translate.BadRequest(fmt.Sprintf("%s: expected an object, got %s", field, pyvalue.JSONType(value)))
}

// mcNotObjects is an item of the array field that is not an object (400). raw is the field's value as
// the client sent it: LiteLLM reads the characters of a string, or the keys of an object, as its items.
func mcNotObjects(field string, raw, item any) error {
	return translate.BadRequest(mcNotObjectsMessage(field, raw, item))
}

// mcNotObjectsMessage says what is wrong with the array field whose item is not an object.
func mcNotObjectsMessage(field string, raw, item any) string {
	if _, isArray := raw.([]any); !isArray {
		return fmt.Sprintf("%s: expected an array of objects, got %s", field, pyvalue.JSONType(raw))
	}
	return fmt.Sprintf("%s: expected an array of objects, got an item that is %s", field, mcArticle(item))
}

// mcInvalid is a request field LiteLLM fails on with a status of no exception of its own (500).
func mcInvalid(field, want string, value any) error {
	return translate.ServerError(fmt.Sprintf("%s: expected %s, got %s", field, want, pyvalue.JSONType(value)))
}

// mcArticle is the JSON type of value with its article: "a string", "an object", "null".
func mcArticle(value any) string {
	switch t := pyvalue.JSONType(value); t {
	case "null":
		return t
	case "array", "object":
		return "an " + t
	default:
		return "a " + t
	}
}

// mcJSON is value as JSON, for a message.
func mcJSON(value any) string {
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(b)
}

// mcNotFound is a 404 (LiteLLM's NotFoundError).
func mcNotFound(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusNotFound, Class: "NotFoundError", Detail: message}
}
