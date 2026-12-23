package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"
)

// deploymentIDs are the ids of the deployments of the document root, in the order of its model_list. root
// is as the file has it: its os.environ/ values are not replaced yet, which LiteLLM does otherwise.
func deploymentIDs(root *yaml.Node) []string {
	doc, _ := pyValue(root, false).(pyDict)
	list, _ := doc.get("model_list").([]any)
	out := make([]string, len(list))
	for i, e := range list {
		entry, _ := e.(pyDict)
		out[i] = deploymentID(entry)
	}
	return out
}

// deploymentID is the id LiteLLM's router gives a deployment. A model_info.id is kept as its text, a null
// one is replaced by a random id; without one it is the hash of the model name and of every key and value
// of litellm_params in their order, api_key included (router_api.deployment_id). Two deployments with the
// same parameters thus share an id, and so what the router keeps by it.
func deploymentID(entry pyDict) string {
	if info, _ := entry.get("model_info").(pyDict); info.has("id") {
		if id := info.get("id"); id != nil {
			return pyStr(id)
		}
		return ids.UUID()
	}
	params, _ := entry.get("litellm_params").(pyDict)
	if roundTrips(params) {
		// the router's core reads the parameters from JSON, which holds no infinity
		params, _ = finite(params).(pyDict)
	}
	h := sha256.New()
	h.Write([]byte(pyStr(entry.get("model_name"))))
	for _, item := range params {
		for _, v := range []any{item.key, item.value} {
			if d, ok := v.(pyDict); ok {
				h.Write([]byte(pyJSON(d)))
			} else {
				h.Write([]byte(pyStr(v)))
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The values of a config as Python holds them: nil, bool, string, *big.Int, float64, pyTime, []any and
// pyDict.
type (
	pyDict []pyItem
	pyItem struct{ key, value any }
	pyTime struct {
		time.Time
		dateOnly, zoned bool
	}
)

func (d pyDict) index(key any) int {
	for i, item := range d {
		if pyRepr(item.key) == pyRepr(key) {
			return i
		}
	}
	return -1
}

func (d pyDict) has(key string) bool { return d.index(key) >= 0 }

func (d pyDict) get(key string) any {
	if i := d.index(key); i >= 0 {
		return d[i].value
	}
	return nil
}

// set replaces the value of key in its place, as a Python dict does.
func (d pyDict) set(key, value any) pyDict {
	if i := d.index(key); i >= 0 {
		d[i].value = value
		return d
	}
	return append(d, pyItem{key, value})
}

// pyValue is n as PyYAML's safe_load reads it (YAML 1.1: yes is true, 1e3 a string, 010 is 8), with the
// os.environ/ strings LiteLLM's proxy replaces: every one but those directly in a list (inList).
func pyValue(n *yaml.Node, inList bool) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return pyValue(n.Content[0], false)
	case yaml.AliasNode:
		return pyValue(n.Alias, inList)
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, c := range n.Content {
			list[i] = pyValue(c, true)
		}
		return list
	case yaml.MappingNode:
		var d pyDict
		for _, pair := range pyPairs(n) {
			d = d.set(pyScalar(pair[0]), pyValue(pair[1], false))
		}
		return d
	case yaml.ScalarNode:
		v := pyScalar(n)
		if s, ok := v.(string); ok && !inList && strings.HasPrefix(s, envPrefix) {
			return envValue(strings.TrimPrefix(s, envPrefix))
		}
		return v
	}
	return nil
}

// envValue is LiteLLM's get_secret of an environment variable: a string, or the bool it spells.
func envValue(name string) any {
	v, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}
	switch strings.ToLower(pytext.Strip(v)) {
	case "true":
		return true
	case "false":
		return false
	}
	return v
}

// pyPairs are the pairs of a mapping, those its merge keys (<<) bring in first (PyYAML's flatten_mapping).
func pyPairs(n *yaml.Node) [][2]*yaml.Node {
	var merged, own [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Tag != "!!merge" {
			own = append(own, [2]*yaml.Node{key, value})
			continue
		}
		if value.Kind == yaml.AliasNode {
			value = value.Alias
		}
		sources := []*yaml.Node{value}
		if value.Kind == yaml.SequenceNode {
			sources = value.Content
		}
		for _, src := range sources {
			if src.Kind == yaml.AliasNode {
				src = src.Alias
			}
			if src.Kind == yaml.MappingNode {
				merged = append(merged, pyPairs(src)...)
			}
		}
	}
	return append(merged, own...)
}

// The plain scalars of YAML 1.1 as PyYAML's resolver tells them.
var (
	plainBool  = regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)
	plainFloat = regexp.MustCompile(`^(?:[-+]?[0-9][0-9_]*\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|` +
		`[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	plainInt = regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|` +
		`[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)
	plainTime = regexp.MustCompile(`^(\d{4})-(\d\d?)-(\d\d?)(?:(?:[Tt]|[ \t]+)(\d\d?):(\d\d):(\d\d)(?:\.(\d*))?` +
		`(?:[ \t]*(?:(Z)|([-+])(\d\d?)(?::(\d\d))?))?)?$`)
	plainDate = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
)

func pyScalar(n *yaml.Node) any {
	s := n.Value
	if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 ||
		n.Style&yaml.TaggedStyle != 0 && n.Tag == "!!str" {
		return s
	}
	switch {
	case s == "" || s == "~" || s == "null" || s == "Null" || s == "NULL":
		return nil
	case plainBool.MatchString(s):
		switch strings.ToLower(s) {
		case "yes", "true", "on":
			return true
		}
		return false
	case plainInt.MatchString(s):
		s = strings.ReplaceAll(s, "_", "")
		if strings.Contains(s, ":") {
			return big.NewInt(int64(sexagesimal(s)))
		}
		if i, ok := new(big.Int).SetString(s, 0); ok {
			return i
		}
	case plainFloat.MatchString(s):
		s = strings.ToLower(strings.ReplaceAll(s, "_", ""))
		if strings.Contains(s, ":") {
			return sexagesimal(s)
		}
		// one out of range reads as an infinity, as in Python
		f, _ := strconv.ParseFloat(strings.Replace(s, ".inf", "inf", 1), 64)
		if s == ".nan" {
			f = math.NaN()
		}
		return f
	case plainDate.MatchString(s) || len(s) > len("2006-01-02") && plainTime.MatchString(s):
		if t, ok := pyTimeOf(plainTime.FindStringSubmatch(s)); ok {
			return t
		}
	}
	return s
}

// sexagesimal reads a number in base 60 (1:30 is 90).
func sexagesimal(s string) float64 {
	sign := 1.0
	if s[0] == '-' {
		sign = -1
	}
	total := 0.0
	for digits := range strings.SplitSeq(strings.TrimLeft(s, "+-"), ":") {
		f, _ := strconv.ParseFloat(digits, 64)
		total = total*60 + f
	}
	return sign * total
}

func pyTimeOf(m []string) (pyTime, bool) {
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	t := pyTime{dateOnly: m[4] == "", zoned: m[8] != "" || m[9] != ""}
	zone := time.UTC
	if m[9] != "" {
		offset := n(10)*3600 + n(11)*60
		if m[9] == "-" {
			offset = -offset
		}
		zone = time.FixedZone("", offset)
	}
	micros, _ := strconv.Atoi((m[7] + "000000")[:6])
	t.Time = time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), micros*1000, zone)
	return t, int(t.Month()) == n(2) && t.Day() == n(3)
}

// pyStr is Python's str() of v.
func pyStr(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case pyTime:
		layout := "2006-01-02"
		if !v.dateOnly {
			layout += " 15:04:05"
			if v.Nanosecond() != 0 {
				layout += ".000000"
			}
			if v.zoned {
				layout += "-07:00"
			}
		}
		return v.Format(layout)
	}
	return pyRepr(v)
}

// pyRepr is Python's repr() of v.
func pyRepr(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case string:
		return pytext.StrRepr(v)
	case *big.Int:
		return v.String()
	case float64:
		return pyFloat(v, "inf", "nan")
	case pyTime:
		return v.repr()
	case []any:
		items := make([]string, len(v))
		for i, e := range v {
			items[i] = pyRepr(e)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case pyDict:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = pyRepr(item.key) + ": " + pyRepr(item.value)
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	return fmt.Sprint(v)
}

func (t pyTime) repr() string {
	date := fmt.Sprintf("%d, %d, %d", t.Year(), int(t.Month()), t.Day())
	if t.dateOnly {
		return "datetime.date(" + date + ")"
	}
	out := fmt.Sprintf("datetime.datetime(%s, %d, %d", date, t.Hour(), t.Minute())
	if micros := t.Nanosecond() / 1000; micros != 0 {
		out += fmt.Sprintf(", %d, %d", t.Second(), micros)
	} else if t.Second() != 0 {
		out += fmt.Sprintf(", %d", t.Second())
	}
	if _, offset := t.Zone(); t.zoned && offset == 0 {
		out += ", tzinfo=datetime.timezone.utc"
	} else if t.zoned {
		days := 0
		if offset < 0 {
			days, offset = -1, offset+24*3600
		}
		delta := fmt.Sprintf("seconds=%d", offset)
		if days != 0 {
			delta = fmt.Sprintf("days=%d, ", days) + delta
		}
		out += ", tzinfo=datetime.timezone(datetime.timedelta(" + delta + "))"
	}
	return out + ")"
}

// pyJSON is Python's json.dumps(v), a value JSON has no form of written as the name of its type.
func pyJSON(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return pyFloat(v, "Infinity", "NaN")
	case string:
		return pytext.Dumps(v)
	case pyTime:
		if v.dateOnly {
			return `"datetime.date"`
		}
		return `"datetime.datetime"`
	case []any:
		items := make([]string, len(v))
		for i, e := range v {
			items[i] = pyJSON(e)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case pyDict:
		items := make([]string, len(v))
		for i, item := range v {
			key, ok := item.key.(string)
			if !ok {
				key = pyJSON(item.key)
			}
			items[i] = pytext.Dumps(key) + ": " + pyJSON(item.value)
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	return pyRepr(v)
}

func pyFloat(f float64, inf, nan string) string {
	switch {
	case math.IsInf(f, 1):
		return inf
	case math.IsInf(f, -1):
		return "-" + inf
	case math.IsNaN(f):
		return nan
	}
	return pytext.FloatRepr(f)
}

// roundTrips is whether JSON reads v back equal to itself.
func roundTrips(v any) bool {
	switch v := v.(type) {
	case float64:
		return !math.IsNaN(v)
	case pyTime:
		return false
	case []any:
		for _, e := range v {
			if !roundTrips(e) {
				return false
			}
		}
	case pyDict:
		for _, item := range v {
			if _, ok := item.key.(string); !ok || !roundTrips(item.value) {
				return false
			}
		}
	}
	return true
}

// finite is v with nil for its infinities.
func finite(v any) any {
	switch v := v.(type) {
	case float64:
		if math.IsInf(v, 0) {
			return nil
		}
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = finite(e)
		}
		return out
	case pyDict:
		out := make(pyDict, len(v))
		for i, item := range v {
			out[i] = pyItem{item.key, finite(item.value)}
		}
		return out
	}
	return v
}
