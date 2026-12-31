package config

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/pyyaml"
)

const (
	includeKey = "include"
	// tagTuple is the tag of a pair of an ordered map (see pyyaml)
	tagTuple = "!!python/tuple"

	keyNotString = "a key is not a string: quote it"
)

// document is a config, the configs it includes merged into it.
type document struct {
	root *yaml.Node
	// files are the included configs, by the nodes that are in them
	files map[*yaml.Node]string
}

// readDocument reads the config b of the file at path as LiteLLM does: as YAML 1.1 (see pyyaml), with the
// configs its include names merged into it.
func readDocument(b []byte, path string) (*document, error) {
	root, err := pyyaml.Load(b)
	if err != nil {
		return nil, err
	}
	if root == nil || root.Tag == "!!null" {
		return nil, errors.New("the config is empty")
	}
	if path, err = filepath.Abs(path); err != nil {
		return nil, err
	}
	if err := topLevel(root); err != nil {
		return nil, err
	}
	d := &document{root: root, files: map[*yaml.Node]string{}}
	if err := d.mergeIncludes(path); err != nil {
		return nil, err
	}
	if err := d.checkMappings(); err != nil {
		return nil, err
	}
	if err := d.checkStrings(); err != nil {
		return nil, err
	}
	pythonText(root)
	return d, nil
}

// nodeError is what is wrong with a node of a config. It does not show the node, which may be a key.
type nodeError struct {
	node *yaml.Node
	what string
}

func (e nodeError) Error() string {
	return fmt.Sprintf("line %d, column %d: %s", e.node.Line, e.node.Column, e.what)
}

// located is err with the file its node is in, for one of an included config.
func (d *document) located(err error) error {
	if e := (nodeError{}); errors.As(err, &e) {
		if file := d.files[e.node]; file != "" {
			return fmt.Errorf("the included config %s: %w", file, err)
		}
	}
	return err
}

// topLevel refuses a config that is not a mapping by names.
func topLevel(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errors.New("the config is not a YAML mapping")
	}
	return checkKeys(n)
}

// checkKeys refuses a mapping with a key that is not a string. The error does not show the key, as it does not
// show a value (see checkStrings).
func checkKeys(n *yaml.Node) error {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Tag != "!!str" && k.Tag != "!!binary" {
			return nodeError{k, keyNotString}
		}
	}
	return nil
}

// checkMappings refuses what LiteLLM does not start with: a key that is not a string in an entry of the
// model_list and its parameters, what its router cannot hold in them, and what is no JSON in the settings.
func (d *document) checkMappings() error {
	root := d.root
	if models := field(root, "model_list"); models != nil {
		for _, m := range models.Content {
			if err := checkKeys(m); err != nil {
				return d.located(err)
			}
			for _, n := range []*yaml.Node{field(m, "litellm_params"), field(m, "model_info")} {
				if err := cmp.Or(checkKeys(n), checkHeld(n)); err != nil {
					return d.located(err)
				}
			}
		}
	}
	for _, name := range []string{"litellm_settings", "general_settings", "router_settings"} {
		if err := checkJSON(field(root, name), 0); err != nil {
			return fmt.Errorf("%s: %w", name, d.located(err))
		}
	}
	return nil
}

// checkHeld refuses an integer of more than 64 bits, and a key that is a date or bytes.
func checkHeld(n *yaml.Node) error {
	if n == nil {
		return nil
	}
	if n.Tag == "!!int" && isBig(n.Value) {
		return nodeError{n, "the number is too large"}
	}
	for i, c := range n.Content {
		if n.Tag == "!!map" && i%2 == 0 && (c.Tag == "!!timestamp" || c.Tag == "!!binary") {
			return nodeError{c, keyNotString}
		}
		if err := checkHeld(c); err != nil {
			return err
		}
	}
	return nil
}

func isBig(value string) bool {
	v, ok := new(big.Int).SetString(value, 10)
	return ok && !v.IsInt64() && !v.IsUint64()
}

// checkJSON refuses a date, a list of pairs, a key that is not a string, and bytes in a value of a section (n at
// depth 0).
func checkJSON(n *yaml.Node, depth int) error {
	if n == nil {
		return nil
	}
	switch n.Tag {
	case "!!timestamp":
		return nodeError{n, "YAML reads the value as a date: quote it"}
	case tagTuple:
		return nodeError{n, "an ordered map cannot be a setting"}
	case "!!binary":
		if depth > 1 {
			return nodeError{n, "bytes cannot be in a setting"}
		}
	case "!!set":
	default:
		if err := checkKeys(n); err != nil {
			return err
		}
	}
	for i, c := range n.Content {
		if n.Tag == "!!map" && i%2 == 0 && c.Tag == "!!binary" {
			continue
		}
		if err := checkJSON(c, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// included is an entry of an include, and the config it is in.
type included struct{ file, declaredIn string }

// mergeIncludes merges the configs the root's include names, and those theirs name after them, into root: a list
// extends the one of its name, any other value replaces it. No config is read twice (LiteLLM's
// resolve_includes).
func (d *document) mergeIncludes(path string) error {
	root := d.root
	pending, err := takeIncludes(root, path)
	if err != nil {
		return err
	}
	loaded := map[string]bool{path: true}
	for ; len(pending) > 0; pending = pending[1:] {
		file := includedPath(pending[0], path)
		if loaded[file] {
			continue
		}
		loaded[file] = true
		n, err := readIncluded(file)
		if err != nil {
			return err
		}
		more, err := takeIncludes(n, file)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		pending = append(pending, more...)
		d.own(n, file)
		for i := 0; i < len(n.Content); i += 2 {
			merge(root, n.Content[i], n.Content[i+1])
		}
	}
	return nil
}

// own makes n and what is in it the file's.
func (d *document) own(n *yaml.Node, file string) {
	d.files[n] = file
	for _, c := range n.Content {
		d.own(c, file)
	}
}

func merge(root, key, value *yaml.Node) {
	at := indexOf(root, key.Value)
	switch {
	case at < 0:
		root.Content = append(root.Content, key, value)
	case value.Kind == yaml.SequenceNode && root.Content[at+1].Kind == yaml.SequenceNode:
		root.Content[at+1].Content = append(root.Content[at+1].Content, value.Content...)
	default:
		root.Content[at+1] = value
	}
}

// indexOf is where the key is in the mapping, -1 without it.
func indexOf(mapping *yaml.Node, key string) int {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// field is the value of the key of a mapping, nil without one.
func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	if at := indexOf(n, key); at >= 0 {
		return n.Content[at+1]
	}
	return nil
}

// takeIncludes removes the include of the config at path from it.
func takeIncludes(n *yaml.Node, path string) ([]included, error) {
	at := indexOf(n, includeKey)
	if at < 0 {
		return nil, nil
	}
	list := n.Content[at+1]
	n.Content = slices.Delete(n.Content, at, at+2)
	if list.Kind != yaml.SequenceNode || slices.ContainsFunc(list.Content, func(e *yaml.Node) bool { return e.Tag != "!!str" }) {
		return nil, fmt.Errorf("line %d: include must be a list of file paths", list.Line)
	}
	var files []included
	for _, e := range list.Content {
		files = append(files, included{e.Value, path})
	}
	return files, nil
}

// includedPath is the file an include names: next to the config it is in, else next to the root config.
func includedPath(i included, root string) string {
	if filepath.IsAbs(i.file) {
		return filepath.Clean(i.file)
	}
	near, far := filepath.Join(filepath.Dir(i.declaredIn), i.file), filepath.Join(filepath.Dir(root), i.file)
	if near == far || !exists(far) {
		return near
	}
	if exists(near) {
		slog.Warn("an included config is next to the config that includes it and next to the root config: the first is read",
			"include", i.file, "in", i.declaredIn, "read", near, "skipped", far)
		return near
	}
	slog.Warn("an included config is not next to the config that includes it: the one next to the root config is read",
		"include", i.file, "in", i.declaredIn, "read", far)
	return far
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readIncluded(path string) (*yaml.Node, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the included config: %w", err)
	}
	n, err := pyyaml.Load(b)
	if err != nil {
		return nil, fmt.Errorf("the included config %s: %w", path, err)
	}
	if n == nil || n.Tag == "!!null" {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, nil
	}
	if err := topLevel(n); err != nil {
		return nil, fmt.Errorf("the included config %s: %w", path, err)
	}
	return n, nil
}

// The settings that are strings of litellm_params and cost_queue.
var modelStrings, queueStrings = stringFields[ModelParams](), stringFields[CostQueue]()

func stringFields[T any]() []string {
	var out []string
	for f := range reflect.TypeFor[T]().Fields() {
		if f.Type.Kind() == reflect.String {
			out = append(out, f.Tag.Get("yaml"))
		}
	}
	return out
}

// checkStrings refuses a value LiteLLM takes only as a string and that YAML reads as something else, such as
// an api_version of 2024-10-21, which is a date: LiteLLM leaves the deployment out or fails its calls. What
// was read may not be what is written (0123 is 83), so it is not used as a string either. The error does not
// show the value, which may be a key.
func (d *document) checkStrings() error {
	root := d.root
	var errs []error
	check := func(name string, n *yaml.Node, allowed ...string) {
		if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!str" || slices.Contains(allowed, n.Tag) {
			return
		}
		what := map[string]string{"!!int": "a number", "!!float": "a number", "!!bool": "true or false", "!!timestamp": "a date", "!!null": "null"}[n.Tag]
		errs = append(errs, d.located(nodeError{n, fmt.Sprintf("YAML reads the %s as %s: quote it", name, cmp.Or(what, n.Tag))}))
	}
	if models := field(root, "model_list"); models != nil {
		for i, m := range models.Content {
			at := fmt.Sprintf("model_list[%d].", i)
			params, info := field(m, "litellm_params"), field(m, "model_info")
			for _, name := range modelStrings {
				check(at+"litellm_params."+name, field(params, name), "!!null")
			}
			if headers := field(params, "extra_headers"); headers != nil && headers.Kind == yaml.MappingNode {
				for j := 0; j < len(headers.Content); j += 2 {
					check(at+"litellm_params.extra_headers"+strings.Replace(shown(headers.Content[j].Value), " ", ".", 1), headers.Content[j+1])
				}
			}
			check(at+"model_info.id", field(info, "id"), "!!null", "!!int", "!!bool")
			check(at+"model_info.base_model", field(info, "base_model"), "!!null")
		}
	}
	general := field(root, "general_settings")
	for _, name := range queueStrings {
		check("general_settings.cost_queue."+name, field(field(general, "cost_queue"), name), "!!null")
	}
	if keys := field(general, "master_key"); keys != nil {
		check("general_settings.master_key", keys, "!!null")
		for _, k := range keys.Content {
			check("general_settings.master_key", k)
		}
	}
	return errors.Join(errs...)
}

// pythonText makes strings of the names and ids of the deployments, as LiteLLM does, and of dates, which Go
// would write with a time.
func pythonText(root *yaml.Node) {
	if models := field(root, "model_list"); models != nil {
		for _, m := range models.Content {
			for _, n := range []*yaml.Node{field(m, "model_name"), field(field(m, "model_info"), "id")} {
				switch {
				case n == nil || n.Kind != yaml.ScalarNode:
				case n.Tag == "!!bool":
					// str(True)
					asString(n, strings.ToUpper(n.Value[:1])+n.Value[1:])
				case n.Tag == "!!int" || n.Tag == "!!float":
					asString(n, n.Value)
				}
			}
		}
	}
	goValues(root)
}

// goValues makes the values of n that yaml.Node decodes otherwise, or not at all, ones it does.
func goValues(n *yaml.Node) {
	switch n.Tag {
	case "!!timestamp":
		asString(n, n.Value)
	case "!!int":
		if isBig(n.Value) {
			n.Tag = "!!float"
		}
	case tagTuple:
		n.Tag = "!!seq"
	}
	for _, c := range n.Content {
		goValues(c)
	}
}

func asString(n *yaml.Node, value string) {
	n.Tag, n.Style, n.Value = "!!str", yaml.DoubleQuotedStyle, value
}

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
