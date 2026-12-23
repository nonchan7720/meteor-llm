package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

const environmentKey = "environment_variables"

// blockedVariables are the environment variables a config cannot set (LiteLLM's _BLOCKED_ENV_KEYS, and the
// one that turns its MCP servers on, in any case).
var blockedVariables = []string{"PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "PYTHONPATH",
	"PYTHONSTARTUP", "PYTHONHOME", "HOME", "USER", "SHELL", "LOGNAME", "NO_PROXY", "no_proxy"}

const mcpVariable = "LITELLM_ENABLE_MCP_STDIO"

// setEnvironment sets the environment_variables of root in the environment of the process, over what is set
// there, and takes the section out of root (LiteLLM's _load_environment_variables). The os.environ/ values of
// the config are replaced before, so they do not see them; the settings that fall back to an environment
// variable do. A variable is named in the log and its value is not: it may be a key.
func setEnvironment(root *yaml.Node) error {
	at := indexOf(root, environmentKey)
	if at < 0 {
		return nil
	}
	section := root.Content[at+1]
	root.Content = slices.Delete(root.Content, at, at+2)
	if !truthy(section) {
		return nil
	}
	if section.Tag != "!!map" {
		return errors.New(environmentKey + " is not a mapping of names to values")
	}
	for i := 0; i < len(section.Content); i += 2 {
		name, ok := textOf(section.Content[i])
		if !ok {
			return errors.New(environmentKey + ": a name is not a string")
		}
		if slices.Contains(blockedVariables, name) || strings.ToUpper(name) == mcpVariable {
			slog.Warn("an environment variable the config may not set is left as it is", "variable", name)
			continue
		}
		value, ok := pythonString(section.Content[i+1])
		if !ok {
			return fmt.Errorf("%s.%s: the value is not UTF-8", environmentKey, name)
		}
		if other, ok := strings.CutPrefix(value, envPrefix); ok && section.Content[i+1].Tag == "!!str" {
			// the value of an environment variable that names another
			if value, ok = os.LookupEnv(other); !ok || flagText(value) != "" {
				continue
			}
		}
		if old, set := os.LookupEnv(name); set && old != value {
			slog.Warn("an environment variable of the config replaces the one of the process", "variable", name)
		}
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("%s: a name or value that no environment variable can have: %w", environmentKey, err)
		}
	}
	return nil
}

// flagText is "true" or "false" for a text LiteLLM's str_to_bool reads as one, else "".
func flagText(value string) string {
	if s := strings.ToLower(strings.TrimSpace(value)); s == "true" || s == "false" {
		return s
	}
	return ""
}

// truthy is whether n is true in Python.
func truthy(n *yaml.Node) bool {
	switch n.Tag {
	case "!!null":
		return false
	case "!!bool":
		return n.Value == "true"
	case "!!int", "!!float":
		return pythonNumber(n.Value) != 0
	case "!!str", "!!binary":
		return n.Value != ""
	}
	return len(n.Content) > 0
}

// pythonType is the name of the Python type of n.
func pythonType(n *yaml.Node) string {
	switch n.Tag {
	case "!!null":
		return "NoneType"
	case "!!binary":
		return "bytes"
	case "!!timestamp":
		if strings.Contains(n.Value, ":") {
			return "datetime.datetime"
		}
		return "datetime.date"
	case "!!seq":
		return "list"
	case "!!map":
		return "dict"
	case tagTuple:
		return "tuple"
	}
	return strings.TrimPrefix(n.Tag, "!!")
}

// pythonString is Python's str() of n once it is a JSON value, as the proxy checks its sections: bytes are
// their text and a set is a list. ok is false for bytes that are not UTF-8.
func pythonString(n *yaml.Node) (text string, ok bool) {
	if text, ok := textOf(n); ok || n.Tag == "!!binary" {
		return text, ok
	}
	var b strings.Builder
	ok = true
	pythonRepr(&b, n, func(raw string) string {
		ok = ok && utf8.ValidString(raw)
		return pytext.StrRepr(raw)
	})
	return b.String(), ok
}

// pythonRepr writes Python's repr() of n, bytes as they gives it.
func pythonRepr(b *strings.Builder, n *yaml.Node, bytes func(string) string) {
	switch n.Tag {
	case "!!str":
		b.WriteString(pytext.StrRepr(n.Value))
	case "!!binary":
		raw, _ := base64.StdEncoding.DecodeString(n.Value)
		b.WriteString(bytes(string(raw)))
	case "!!null":
		b.WriteString("None")
	case "!!bool":
		b.WriteString(strings.ToUpper(n.Value[:1]) + n.Value[1:])
	case "!!float":
		// .inf and .nan
		b.WriteString(strings.Replace(strings.TrimPrefix(n.Value, "."), "-.", "-", 1))
	case "!!map":
		b.WriteByte('{')
		for i := 0; i < len(n.Content); i += 2 {
			if i > 0 {
				b.WriteString(", ")
			}
			pythonRepr(b, n.Content[i], bytes)
			b.WriteString(": ")
			pythonRepr(b, n.Content[i+1], bytes)
		}
		b.WriteByte('}')
	case "!!seq", "!!set", tagTuple:
		step := 1
		if n.Tag == "!!set" {
			step = 2
		}
		b.WriteByte('[')
		for i := 0; i < len(n.Content); i += step {
			if i > 0 {
				b.WriteString(", ")
			}
			pythonRepr(b, n.Content[i], bytes)
		}
		b.WriteByte(']')
	default:
		b.WriteString(n.Value)
	}
}

// bytesRepr is Python's repr() of bytes.
func bytesRepr(raw string) string {
	quote := byte('\'')
	if strings.Contains(raw, "'") && !strings.Contains(raw, `"`) {
		quote = '"'
	}
	b := []byte{'b', quote}
	for i := range len(raw) {
		switch c := raw[i]; {
		case c == quote || c == '\\':
			b = append(b, '\\', c)
		case c == '\n':
			b = append(b, `\n`...)
		case c == '\r':
			b = append(b, `\r`...)
		case c == '\t':
			b = append(b, `\t`...)
		case c < ' ' || c > '~':
			b = fmt.Appendf(b, `\x%02x`, c)
		default:
			b = append(b, c)
		}
	}
	return string(append(b, quote))
}

// modelNames are the names LiteLLM makes of a model_name: the one it lists the models by, str(), and the one
// of the model group its router knows. They are the same for a string, and not for true (True and true) or
// 1.0e-7 (1e-07 and 1e-7), whose deployment no call reaches.
func modelNames(n *yaml.Node) (group, listed string) {
	if n.Tag == "!!str" {
		return n.Value, n.Value
	}
	var b strings.Builder
	pythonRepr(&b, n, bytesRepr)
	listed = b.String()
	switch n.Tag {
	case "!!bool":
		return n.Value, listed
	case "!!float":
		if text := jsonNumber(n.Value); text != "null" {
			return text, listed
		}
		return "None", listed
	case "!!timestamp":
		return strings.Replace(listed, " ", "T", 1), listed
	case "!!set":
		listed = "{" + strings.Trim(listed, "[]") + "}"
	case "!!seq", "!!map":
		var b strings.Builder
		jsonText(&b, n)
		return b.String(), listed
	}
	return listed, listed
}

func jsonNumber(value string) string {
	f := pythonNumber(value)
	if strings.Contains(value, "inf") || strings.Contains(value, "nan") {
		return "null"
	}
	return pytext.OrjsonFloat(f)
}

// jsonText writes n as the router does, compact and in its order.
func jsonText(b *strings.Builder, n *yaml.Node) {
	text := func(s string) {
		var out strings.Builder
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		// a string encodes
		_ = enc.Encode(s)
		b.WriteString(strings.TrimSuffix(out.String(), "\n"))
	}
	switch n.Tag {
	case "!!null", "!!bool", "!!int":
		b.WriteString(n.Value)
	case "!!float":
		b.WriteString(jsonNumber(n.Value))
	case "!!map":
		b.WriteByte('{')
		for i := 0; i < len(n.Content); i += 2 {
			if i > 0 {
				b.WriteByte(',')
			}
			text(n.Content[i].Value)
			b.WriteByte(':')
			jsonText(b, n.Content[i+1])
		}
		b.WriteByte('}')
	case "!!seq":
		b.WriteByte('[')
		for i, c := range n.Content {
			if i > 0 {
				b.WriteByte(',')
			}
			jsonText(b, c)
		}
		b.WriteByte(']')
	default:
		text(n.Value)
	}
}
