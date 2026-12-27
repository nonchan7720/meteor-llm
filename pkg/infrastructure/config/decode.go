package config

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// typeError is a value the decoder cannot make one of the setting's type: its line, and the type.
var typeError = regexp.MustCompile(`(?s)^line (\d+): cannot unmarshal .* into (\S+)$`)

// plainName is a name that may be shown: words, as the names of settings, headers and providers are. Any other may be a key
// written as a name.
var plainName = regexp.MustCompile(`^([a-z]+([_/-][a-z]+)*|([A-Z][a-z]+)+)$`)

// shown is " name" for one that may be shown.
func shown(name string) string {
	if plainName.MatchString(name) {
		return " " + name
	}
	return ""
}

// decode reads the settings of the document. An error names the setting and where it is written, never its
// value, which may be a key.
func (d *document) decode(cfg *Config) error {
	if err := d.checkNames(d.root, reflect.TypeFor[Config]()); err != nil {
		return err
	}
	// the decoder says only on which line a value is: make that the number of the node
	var nodes []*yaml.Node
	var lines []int
	var number func(n *yaml.Node)
	number = func(n *yaml.Node) {
		nodes, lines = append(nodes, n), append(lines, n.Line)
		n.Line = len(nodes) - 1
		for _, c := range n.Content {
			number(c)
		}
	}
	number(d.root)
	err := d.root.Decode(cfg)
	// a node an alias repeats has the line it was given first
	for i := len(nodes) - 1; i >= 0; i-- {
		nodes[i].Line = lines[i]
	}
	if err == nil {
		return nil
	}
	var errs []error
	if e := (nodeError{}); errors.As(err, &e) {
		return d.located(nodeError{e.node, d.name(e.node) + " " + e.what})
	} else if t := (*yaml.TypeError)(nil); errors.As(err, &t) {
		for _, text := range t.Errors {
			m := typeError.FindStringSubmatch(text)
			if m == nil {
				return errors.New("the config cannot be read")
			}
			i, _ := strconv.Atoi(m[1])
			errs = append(errs, d.located(nodeError{nodes[i], d.name(nodes[i]) + " is not " + typeText(m[2])}))
		}
		return errors.Join(errs...)
	}
	return errors.New("the config cannot be read")
}

func typeText(name string) string {
	switch {
	case strings.HasPrefix(name, "[]"):
		return "a list"
	case strings.HasPrefix(name, "map["), strings.HasPrefix(name, "config."):
		return "a mapping"
	case name == "string":
		return "a string"
	case name == "bool":
		return "true or false"
	case strings.HasPrefix(name, "int"):
		return "a whole number"
	}
	return "a number"
}

// checkNames refuses a name in n that is not a setting of the type t, which holds n.
func (d *document) checkNames(n *yaml.Node, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode:
		for _, c := range n.Content {
			if err := d.checkNames(c, t.Elem()); err != nil {
				return err
			}
		}
	case t.Kind() == reflect.Struct && t != reflect.TypeFor[yaml.Node]() && n.Kind == yaml.MappingNode:
		fields, inline := fieldTypes(t)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			f, ok := fields[k.Value]
			if !ok && !inline {
				at := ""
				if n != d.root {
					at = " of " + d.name(n)
				}
				return d.located(nodeError{k, "the name" + shown(k.Value) + " is not a setting" + at})
			}
			if ok {
				if err := d.checkNames(n.Content[i+1], f); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// fieldTypes are the settings of a struct by name, and whether it keeps the others.
func fieldTypes(t reflect.Type) (map[string]reflect.Type, bool) {
	out, inline := map[string]reflect.Type{}, false
	for f := range t.Fields() {
		name, options, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name != "" {
			out[name] = f.Type
		}
		inline = inline || options == "inline"
	}
	return out, inline
}

// name is the setting n is, or the one it is in, as model_list[0].litellm_params.timeout.
func (d *document) name(n *yaml.Node) string {
	var find func(at *yaml.Node, t reflect.Type, name string) (string, bool)
	find = func(at *yaml.Node, t reflect.Type, name string) (string, bool) {
		if at == n {
			return name, true
		}
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		var fields map[string]reflect.Type
		if t != nil && t.Kind() == reflect.Struct {
			fields, _ = fieldTypes(t)
		}
		for i, c := range at.Content {
			next, elem := "", reflect.Type(nil)
			switch {
			case at.Kind == yaml.SequenceNode:
				next = fmt.Sprintf("%s[%d]", name, i)
				if t != nil && t.Kind() == reflect.Slice {
					elem = t.Elem()
				}
			case i%2 == 0:
				continue
			default:
				key := at.Content[i-1].Value
				if elem = fields[key]; elem == nil && shown(key) == "" {
					next = "a value of " + strings.TrimPrefix(name, "a value of ")
				} else {
					next = strings.TrimPrefix(name+"."+key, ".")
				}
			}
			if s, ok := find(c, elem, next); ok {
				return s, true
			}
		}
		return "", false
	}
	if s, ok := find(d.root, reflect.TypeFor[Config](), ""); ok && s != "" {
		return s
	}
	return "the config"
}
