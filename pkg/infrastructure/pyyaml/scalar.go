package pyyaml

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The forms of a plain scalar (yaml/resolver.py), in the order they are tried.
var forms = []struct {
	tag  string
	form *regexp.Regexp
}{
	{tagBool, regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)},
	{tagFloat, regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?` +
		`|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?` +
		`|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*` +
		`|[-+]?\.(?:inf|Inf|INF)` +
		`|\.(?:nan|NaN|NAN))$`)},
	{tagInt, regexp.MustCompile(`^(?:[-+]?0b[0-1_]+` +
		`|[-+]?0[0-7_]+` +
		`|[-+]?(?:0|[1-9][0-9_]*)` +
		`|[-+]?0x[0-9a-fA-F_]+` +
		`|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)},
	{tagMerge, regexp.MustCompile(`^<<$`)},
	{tagNull, regexp.MustCompile(`^(?:~|null|Null|NULL|)$`)},
	{tagTimestamp, regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}` +
		`|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}(?:[Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9]{1,2}(?::[0-9]{2})?))?)$`)},
	{tagValue, regexp.MustCompile(`^=$`)},
}

// resolve is the tag of a plain scalar.
func resolve(value string) string {
	for _, f := range forms {
		if f.form.MatchString(value) {
			return f.tag
		}
	}
	return tagStr
}

// construct is the canonical text of the value of a scalar with the tag (see Load).
func construct(tag, text string) (string, error) {
	switch tag {
	case tagStr:
		return text, nil
	case tagNull:
		return "null", nil
	case tagBool:
		switch strings.ToLower(text) {
		case "yes", "true", "on":
			return "true", nil
		case "no", "false", "off":
			return "false", nil
		}
		return "", fmt.Errorf("%q is not a boolean", text)
	case tagInt:
		if v, ok := integer(text); ok {
			return v.String(), nil
		}
		return "", fmt.Errorf("%q is not an integer", text)
	case tagFloat:
		v, ok := float(text)
		switch {
		case !ok:
			return "", fmt.Errorf("%q is not a number", text)
		case math.IsNaN(v):
			return ".nan", nil
		case math.IsInf(v, 1):
			return ".inf", nil
		case math.IsInf(v, -1):
			return "-.inf", nil
		}
		return pytext.FloatRepr(v), nil
	case tagBinary:
		return binary(text)
	case tagTimestamp:
		return timestamp(text)
	}
	return "", fmt.Errorf("could not determine a constructor for the tag %q", tag)
}

// signed splits the sign off a number written without its underscores.
func signed(text string) (negative bool, digits string) {
	if text != "" && (text[0] == '-' || text[0] == '+') {
		return text[0] == '-', text[1:]
	}
	return false, text
}

// integer is construct_yaml_int.
func integer(text string) (*big.Int, bool) {
	negative, digits := signed(strings.ReplaceAll(text, "_", ""))
	v := new(big.Int)
	ok := false
	switch {
	case digits == "":
		return nil, false
	case digits == "0":
		ok = true
	case strings.HasPrefix(digits, "0b"):
		v, ok = pyInt(digits[2:], 2)
	case strings.HasPrefix(digits, "0x"):
		v, ok = pyInt(digits[2:], 16)
	case digits[0] == '0':
		v, ok = pyInt(digits, 8)
	case strings.Contains(digits, ":"):
		for part := range strings.SplitSeq(digits, ":") {
			var d *big.Int
			if d, ok = pyInt(part, 10); !ok {
				return nil, false
			}
			v.Add(v.Mul(v, big.NewInt(60)), d)
		}
	default:
		v, ok = pyInt(digits, 10)
	}
	if !ok {
		return nil, false
	}
	if negative {
		v.Neg(v)
	}
	return v, true
}

// maxDigits is the longest decimal number Python reads (sys.int_info.default_max_str_digits).
const maxDigits = 4300

// pyInt is Python's int(text, base) of text without underscores.
func pyInt(text string, base int) (*big.Int, bool) {
	negative, digits := signed(pytext.Strip(text))
	if prefix := map[int]string{2: "0b", 8: "0o", 16: "0x"}[base]; prefix != "" && len(digits) > 2 && strings.EqualFold(digits[:2], prefix) {
		digits = digits[2:]
	}
	if digits == "" || digits[0] == '-' || digits[0] == '+' || base == 10 && len(digits) > maxDigits {
		return nil, false
	}
	v, ok := new(big.Int).SetString(digits, base)
	if ok && negative {
		v.Neg(v)
	}
	return v, ok
}

// float is construct_yaml_float.
func float(text string) (float64, bool) {
	negative, digits := signed(strings.ToLower(strings.ReplaceAll(text, "_", "")))
	var v float64
	switch {
	case digits == "":
		return 0, false
	case digits == ".inf":
		v = math.Inf(1)
	case digits == ".nan":
		return math.NaN(), true
	case strings.Contains(digits, ":"):
		// from the last part on, as Python adds them
		parts := strings.Split(digits, ":")
		base := 1.0
		for _, part := range slices.Backward(parts) {
			d, ok := pyFloat(part)
			if !ok {
				return 0, false
			}
			v += d * base
			base *= 60
		}
	default:
		var ok bool
		if v, ok = pyFloat(digits); !ok {
			return 0, false
		}
	}
	if negative {
		v = -v
	}
	return v, true
}

// pyFloat is Python's float(text) of text without underscores.
func pyFloat(text string) (float64, bool) {
	text = pytext.Strip(text)
	if _, digits := signed(text); strings.HasPrefix(digits, "0x") {
		return 0, false
	}
	v, err := strconv.ParseFloat(text, 64)
	// too large is infinite
	return v, err == nil || errors.Is(err, strconv.ErrRange)
}

var timestampForm = regexp.MustCompile(`^([0-9]{4})-([0-9][0-9]?)-([0-9][0-9]?)` +
	`(?:(?:[Tt]|[ \t]+)([0-9][0-9]?):([0-9][0-9]):([0-9][0-9])(?:\.([0-9]*))?` +
	`(?:[ \t]*(Z|([-+])([0-9][0-9]?)(?::([0-9][0-9]))?))?)?$`)

// timestamp is str() of the date, or date and time, that construct_yaml_timestamp makes.
func timestamp(text string) (string, error) {
	m := timestampForm.FindStringSubmatch(text)
	if m == nil {
		return "", fmt.Errorf("%q is not a date", text)
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	year, month, day := n(1), n(2), n(3)
	d := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if year < 1 || d.Year() != year || int(d.Month()) != month || d.Day() != day {
		return "", fmt.Errorf("%q is not a date that exists", text)
	}
	out := d.Format("2006-01-02")
	if m[4] == "" {
		return out, nil
	}
	if n(4) > 23 || n(5) > 59 || n(6) > 59 {
		return "", fmt.Errorf("%q is not a time that exists", text)
	}
	out += fmt.Sprintf(" %02d:%02d:%02d", n(4), n(5), n(6))
	if fraction := (m[7] + "000000")[:6]; fraction != "000000" {
		out += "." + fraction
	}
	switch {
	case m[9] != "":
		minutes := n(10)*60 + n(11)
		if minutes >= 24*60 {
			return "", fmt.Errorf("%q is not a time zone that exists", text)
		}
		sign := m[9]
		if minutes == 0 {
			sign = "+"
		}
		out += fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60)
	case m[8] != "":
		out += "+00:00"
	}
	return out, nil
}

// identity tells the keys apart that a Python dict does: numbers and booleans are equal by value.
func identity(key *yaml.Node) string {
	switch key.Tag {
	case tagBool:
		if key.Value == "true" {
			return "number 1"
		}
		return "number 0"
	case tagInt:
		return "number " + key.Value
	case tagFloat:
		if f, ok := new(big.Float).SetString(key.Value); ok && f.IsInt() {
			// as large as a float is, exactly
			v, _ := strconv.ParseFloat(key.Value, 64)
			i, _ := new(big.Float).SetFloat64(v).Int(nil)
			return "number " + i.String()
		}
		return "float " + key.Value
	}
	return key.Tag + " " + key.Value
}
