package router

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Encode is the cooldown as LiteLLM's proxy stores it: json.dumps of its dict, in its order, with
// a whole cooldown time written as an int.
func (c Cooldown) Encode() string {
	var b strings.Builder
	b.WriteString(`{"exception_received": `)
	pytext.EncodeJSON(&b, c.ExceptionReceived, ", ", ": ", true)
	b.WriteString(`, "status_code": `)
	pytext.EncodeJSON(&b, c.StatusCode, ", ", ": ", true)
	b.WriteString(`, "timestamp": `)
	b.WriteString(pytext.FloatRepr(c.Timestamp))
	b.WriteString(`, "cooldown_time": `)
	if c.CooldownTime == math.Trunc(c.CooldownTime) && math.Abs(c.CooldownTime) < 1e15 {
		b.WriteString(strconv.FormatInt(int64(c.CooldownTime), 10))
	} else {
		b.WriteString(pytext.FloatRepr(c.CooldownTime))
	}
	b.WriteString("}")
	return b.String()
}

var errBadCooldown = errors.New("not a cooldown")

// DecodeCooldown reads a cooldown as LiteLLM stores it: JSON, or a Python dict's repr (its sync
// path). The timestamp and cooldown time must be numbers.
func DecodeCooldown(s string) (Cooldown, error) {
	var v any
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	if err := d.Decode(&v); err != nil || d.More() {
		if v, err = pytext.Literal(s); err != nil {
			return Cooldown{}, err
		}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return Cooldown{}, errBadCooldown
	}
	timestamp, ok1 := jsonvalue.Float(m["timestamp"])
	cooldown, ok2 := jsonvalue.Float(m["cooldown_time"])
	if !ok1 || !ok2 {
		return Cooldown{}, errBadCooldown
	}
	return Cooldown{
		ExceptionReceived: pytext.Str(m["exception_received"]),
		StatusCode:        pytext.Str(m["status_code"]),
		Timestamp:         timestamp,
		CooldownTime:      cooldown,
	}, nil
}
