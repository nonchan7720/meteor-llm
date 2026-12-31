package proxy

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// opQuery is the query a call on a stored response is sent with, made of the client's query string: the parameters its
// API has, as LiteLLM writes them, and no other. stream is whether it asks for the response's events. drop leaves out a
// value that is not valid (drop_params), which is refused else. A deletion and a cancellation have no parameters.
func opQuery(ct hook.CallType, raw string, drop bool) (query string, stream bool, err error) {
	// a pair that cannot be read is left out
	given, _ := url.ParseQuery(raw)
	switch ct {
	case hook.CallTypeGetResponses:
		return getQuery(given, drop)
	case hook.CallTypeListInputItems:
		query, err = inputItemsQuery(given, drop)
	}
	return query, false, err
}

// orderedQuery is a query string whose parameters keep the order they are added in.
type orderedQuery struct{ strings.Builder }

func (q *orderedQuery) add(key string, values ...string) {
	for _, v := range values {
		if q.Len() > 0 {
			q.WriteByte('&')
		}
		q.WriteString(url.QueryEscape(key) + "=" + url.QueryEscape(v))
	}
}

func getQuery(given url.Values, drop bool) (string, bool, error) {
	var q orderedQuery
	for _, k := range []string{"include", "include[]", "include_obfuscation"} {
		q.add(k, given[k]...)
	}
	stream := false
	if vs := given["stream"]; len(vs) > 0 {
		value := strings.ToLower(vs[0])
		switch {
		case len(vs) == 1 && (value == "true" || value == "false"):
			stream = value == "true"
		case !drop:
			return "", false, invalidQuery("stream", "true or false", vs)
		}
	}
	if !stream {
		return q.String(), false, nil
	}
	q.add("stream", "true")
	if vs := given["starting_after"]; len(vs) > 0 {
		n, ok := queryCount(vs)
		if ok {
			q.add("starting_after", n)
		} else if !drop {
			return "", false, invalidQuery("starting_after", "an integer >= 0", vs)
		}
	}
	return q.String(), true, nil
}

func inputItemsQuery(given url.Values, drop bool) (string, error) {
	var q orderedQuery
	for _, k := range []string{"after", "before"} {
		vs := given[k]
		switch {
		case len(vs) == 1 && vs[0] != "":
			q.add(k, vs[0])
		case len(vs) > 1 && !drop:
			return "", invalidQuery(k, "a single item id", vs)
		}
	}
	var include []string
	for _, v := range given["include"] {
		include = append(include, strings.Split(v, ",")...)
	}
	for _, v := range append(include, given["include[]"]...) {
		if v != "" {
			q.add("include[]", v)
		}
	}
	limit, order := "20", "desc"
	if vs := given["limit"]; len(vs) > 0 && (len(vs) > 1 || vs[0] != "") {
		n, ok := queryCount([]string{strings.TrimPrefix(vs[0], "+")})
		if ok && len(vs) == 1 {
			limit = n
		} else if !drop {
			return "", invalidQuery("limit", "an integer >= 0", vs)
		}
	}
	if vs := given["order"]; len(vs) > 0 && (len(vs) > 1 || vs[0] != "") {
		if len(vs) == 1 && (vs[0] == "asc" || vs[0] == "desc") {
			order = vs[0]
		} else if !drop {
			return "", invalidQuery("order", "asc or desc", vs)
		}
	}
	q.add("limit", limit)
	q.add("order", order)
	return q.String(), nil
}

// queryCount is the whole number vs, a parameter's only value, writes in digits.
func queryCount(vs []string) (string, bool) {
	if len(vs) != 1 || vs[0] == "" || strings.Trim(vs[0], "0123456789") != "" {
		return "", false
	}
	n, err := strconv.ParseInt(vs[0], 10, 64)
	return strconv.FormatInt(n, 10), err == nil
}

func invalidQuery(param, expected string, got []string) error {
	var value any = got[0]
	if len(got) > 1 {
		list := make([]any, len(got))
		for i, v := range got {
			list[i] = v
		}
		value = list
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Param: param,
		Detail: fmt.Sprintf("Invalid '%s': expected %s, got %s", param, expected, pytext.Repr(value))}
}
