package decisions

import (
	"fmt"
	"regexp"
	"strconv"
	"unicode/utf8"
)

// The checks of LiteLLM's pydantic models of a System One request (litellm/types/decisions.py),
// in its lax mode on JSON data. Each validator records what is wrong in an issues and returns the
// value as the model keeps it.

// ws is the class of what pydantic's regular expressions (Rust's regex crate) take \s for:
// Unicode's White_Space.
const ws = `\t\n\v\f\r\x{85}\p{Z}`

var (
	// imagePattern is DecisionsImage's string form: a base64 data URL of an image, or an http(s) URL.
	imagePattern = regexp.MustCompile(`^(?i:data:image/[^;,` + ws + `]+(?:;[^;,` + ws + `]+)*;base64,[A-Za-z0-9+/_-]+={0,2}|https?://[^` + ws + `]+)$`)
	// imageType, audioType and videoType are the content_type of a base64 image, clip or video.
	imageType = regexp.MustCompile(`^image/[^` + ws + `]+$`)
	audioType = regexp.MustCompile(`^audio/[^` + ws + `]+$`)
	videoType = regexp.MustCompile(`^video/[^` + ws + `]+$`)
	// audioURL and videoURL are DecisionsAudio's and DecisionsVideo's string form.
	audioURL = regexp.MustCompile(`^data:audio/[^;,` + ws + `]+;base64,.+$`)
	videoURL = regexp.MustCompile(`^data:video/[^;,` + ws + `]+;base64,.+$`)
	// assetData is DecisionsAsset's data_base64: standard base64, no data: prefix.
	assetData = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
	// assetReference is DecisionsAssetReference's pattern, which pydantic searches for anywhere.
	assetReference = regexp.MustCompile(`[^` + ws + `]`)
)

const (
	maxChoiceCriteria = 255
	maxScoreCriteria  = 10
	maxAudioClips     = 4
	maxVideoClips     = 2
	// maxAssetReferenceBytes is MAX_ASSET_REFERENCE_BYTES.
	maxAssetReferenceBytes = 1024
)

// isJSON reports whether v is a DecisionsJSON: a string, an object or an array.
func isJSON(v any) bool {
	switch v.(type) {
	case string, object, []any:
		return true
	}
	return false
}

// checkJSON requires v to be a DecisionsJSON (or null, when nullable).
func checkJSON(is *issues, loc string, v any, nullable bool) {
	if isJSON(v) || (nullable && v == nil) {
		return
	}
	is.add(loc, "expected a string, an object or an array, got "+kind(v))
}

// question is one validated question of a request.
type question struct {
	name string
	// typ is noul, choice, score or box
	typ string
	// instructions and criteria are the question's, nil when absent or null
	instructions any
	criteria     any
	// extras are the question's other members, in their order (pydantic's model_extra)
	extras object
}

var questionFields = map[string]bool{"type": true, "instructions": true, "criteria": true}

// checkQuestions validates DecisionQuestionMap: an object of at least one named question.
func checkQuestions(is *issues, v any, present bool) []question {
	const loc = "questions"
	if !present {
		is.missing(loc)
		return nil
	}
	o, ok := v.(object)
	if !ok {
		is.add(loc, "expected an object of named questions, got "+kind(v))
		return nil
	}
	out := make([]question, 0, len(o))
	for _, m := range o {
		if m.key == "" {
			is.add(loc, "a question's name must not be empty")
			continue
		}
		if q, ok := checkQuestion(is, joinLoc(loc, m.key), m.key, m.val); ok {
			out = append(out, q)
		}
	}
	if len(o) == 0 {
		is.add(loc, "expected at least one question")
	}
	return out
}

func checkQuestion(is *issues, loc, name string, v any) (question, bool) {
	o, ok := v.(object)
	if !ok {
		is.add(loc, "expected a question object, got "+kind(v))
		return question{}, false
	}
	t, hasType := o.get("type")
	if !hasType {
		is.add(loc, "a question needs a type: noul, choice, score or box")
		return question{}, false
	}
	typ, _ := t.(string)
	switch typ {
	case "noul", "choice", "score", "box":
	default:
		is.add(loc, "unknown question type "+describe(t)+": expected noul, choice, score or box")
		return question{}, false
	}
	q := question{name: name, typ: typ, instructions: o.value("instructions"), criteria: o.value("criteria")}
	for _, m := range o {
		if !questionFields[m.key] {
			q.extras = append(q.extras, m)
		}
	}
	before := len(*is)
	criteria, hasCriteria := o.get("criteria")
	instructions, hasInstructions := o.get("instructions")
	switch typ {
	case "noul":
		checkJSON(is, joinLoc(loc, "instructions"), instructions, true)
		if criteria != nil {
			checkNoulCriteria(is, joinLoc(loc, "criteria"), criteria)
		}
		if len(*is) == before && instructions == nil && criteria == nil {
			is.add(loc, "a noul question requires instructions or criteria")
		}
	case "choice":
		checkJSON(is, joinLoc(loc, "instructions"), instructions, true)
		checkChoiceCriteria(is, joinLoc(loc, "criteria"), criteria, hasCriteria)
	case "score":
		checkJSON(is, joinLoc(loc, "instructions"), instructions, true)
		checkScoreCriteria(is, joinLoc(loc, "criteria"), criteria, hasCriteria)
	case "box":
		if !hasInstructions {
			is.missing(joinLoc(loc, "instructions"))
		} else {
			checkJSON(is, joinLoc(loc, "instructions"), instructions, false)
		}
		// criteria is no field of a box question: an extra member
		q.criteria = nil
		if hasCriteria {
			q.extras = nil
			for _, m := range o {
				if m.key != "type" && m.key != "instructions" {
					q.extras = append(q.extras, m)
				}
			}
		}
	}
	return q, len(*is) == before
}

// checkNoulCriteria validates NoulCriteria: an object keyed by "true" and "false".
func checkNoulCriteria(is *issues, loc string, v any) {
	o, ok := v.(object)
	if !ok {
		is.add(loc, "expected an object keyed by \"true\" and \"false\", got "+kind(v))
		return
	}
	for _, m := range o {
		if m.key != "true" && m.key != "false" {
			is.add(loc, "unknown key "+strconv.Quote(m.key)+": expected \"true\" or \"false\"")
			continue
		}
		checkJSON(is, joinLoc(loc, m.key), m.val, true)
	}
}

// checkChoiceCriteria validates a choice's criteria: 1 to 255 labels, each with an optional
// description.
func checkChoiceCriteria(is *issues, loc string, v any, present bool) {
	if !present {
		is.missing(loc)
		return
	}
	o, ok := v.(object)
	if !ok {
		is.add(loc, "expected an object of labels, got "+kind(v))
		return
	}
	before := len(*is)
	for _, m := range o {
		checkJSON(is, joinLoc(loc, m.key), m.val, true)
	}
	if len(*is) == before {
		checkCount(is, loc, len(o), 1, maxChoiceCriteria, "labels")
	}
}

// checkScoreCriteria validates a score's criteria: 1 to 10 levels, lowest first.
func checkScoreCriteria(is *issues, loc string, v any, present bool) {
	if !present {
		is.missing(loc)
		return
	}
	a, ok := v.([]any)
	if !ok {
		is.add(loc, "expected an array of levels, got "+kind(v))
		return
	}
	before := len(*is)
	for i, e := range a {
		checkJSON(is, loc+"["+strconv.Itoa(i)+"]", e, false)
	}
	if len(*is) == before {
		checkCount(is, loc, len(a), 1, maxScoreCriteria, "levels")
	}
}

func checkCount(is *issues, loc string, n, lo, hi int, what string) {
	switch {
	case n < lo:
		is.add(loc, fmt.Sprintf("expected at least %d %s, got %d", lo, what, n))
	case n > hi:
		is.add(loc, fmt.Sprintf("expected at most %d %s, got %d", hi, what, n))
	}
}

// checkState validates the state: a required DecisionsJSON.
func checkState(is *issues, v any, present bool) {
	if !present {
		is.missing("state")
		return
	}
	checkJSON(is, "state", v, false)
}

// base64Media validates the {content_type, base64} form of an image, clip or video (extra
// members forbidden).
func base64Media(is *issues, loc string, o object, contentType *regexp.Regexp, what string) {
	ct, hasType := o.get("content_type")
	switch s, ok := ct.(string); {
	case !hasType:
		is.missing(joinLoc(loc, "content_type"))
	case !ok:
		is.add(joinLoc(loc, "content_type"), "expected a string, got "+kind(ct))
	case !contentType.MatchString(s):
		is.add(joinLoc(loc, "content_type"), "expected an "+what+"/* media type")
	}
	b, hasData := o.get("base64")
	switch s, ok := b.(string); {
	case !hasData:
		is.missing(joinLoc(loc, "base64"))
	case !ok:
		is.add(joinLoc(loc, "base64"), "expected a string, got "+kind(b))
	case s == "":
		is.add(joinLoc(loc, "base64"), "must not be empty")
	}
	for _, m := range o {
		if m.key != "content_type" && m.key != "base64" {
			is.add(joinLoc(loc, m.key), "unknown member")
		}
	}
}

// checkImage validates one DecisionsImage.
func checkImage(is *issues, loc string, v any) {
	switch x := v.(type) {
	case string:
		if !imagePattern.MatchString(x) {
			is.add(loc, "expected a data:image/...;base64, URL or an http(s) URL")
		}
	case object:
		base64Media(is, loc, x, imageType, "image")
	default:
		is.add(loc, "expected a string or an object, got "+kind(v))
	}
}

// checkClip validates one DecisionsAudio or DecisionsVideo.
func checkClip(is *issues, loc string, v any, url, contentType *regexp.Regexp, what string) {
	switch x := v.(type) {
	case string:
		if !url.MatchString(x) {
			is.add(loc, "expected a data:"+what+"/...;base64, URL")
		}
	case object:
		base64Media(is, loc, x, contentType, what)
	default:
		is.add(loc, "expected a string or an object, got "+kind(v))
	}
}

// checkClips validates the audio or videos of a request: null (none) or an array of at most max.
// It returns them as the upstream body writes them.
func checkClips(is *issues, loc string, v any, max int, url, contentType *regexp.Regexp, what string) []any {
	if v == nil {
		return nil
	}
	a, ok := v.([]any)
	if !ok {
		is.add(loc, "expected an array, got "+kind(v))
		return nil
	}
	before := len(*is)
	out := make([]any, len(a))
	for i, e := range a {
		checkClip(is, loc+"["+strconv.Itoa(i)+"]", e, url, contentType, what)
		out[i] = e
		if o, ok := e.(object); ok {
			// a clip object as model_dump writes it: its fields in the model's order
			out[i] = object{{"content_type", o.value("content_type")}, {"base64", o.value("base64")}}
		}
	}
	if len(*is) == before {
		checkCount(is, loc, len(a), 0, max, "items")
	}
	return out
}

// checkAssetReference validates DecisionsAssetReference.
func checkAssetReference(is *issues, loc, ref string) {
	switch {
	case !assetReference.MatchString(ref):
		is.add(loc, "an asset reference needs a character that is not whitespace")
	case len(ref) > maxAssetReferenceBytes:
		is.add(loc, fmt.Sprintf("an asset reference can be at most %d bytes of UTF-8", maxAssetReferenceBytes))
	}
}

// asset is a validated DecisionsAsset, as model_dump(exclude_none=True) writes it.
func checkAsset(is *issues, loc string, v any) object {
	o, ok := v.(object)
	if !ok {
		is.add(loc, "expected an asset object, got "+kind(v))
		return nil
	}
	var out object
	if t := o.value("type"); t != nil {
		if t != "image" {
			is.add(joinLoc(loc, "type"), "expected \"image\"")
		}
		out = append(out, member{"type", t})
	}
	f, hasFormat := o.get("format")
	switch f {
	case "png", "jpg", "jpeg":
	default:
		if hasFormat {
			is.add(joinLoc(loc, "format"), "expected \"png\", \"jpg\" or \"jpeg\"")
		} else {
			is.missing(joinLoc(loc, "format"))
		}
	}
	out = append(out, member{"format", f})
	d, hasData := o.get("data_base64")
	switch s, ok := d.(string); {
	case !hasData:
		is.missing(joinLoc(loc, "data_base64"))
	case !ok:
		is.add(joinLoc(loc, "data_base64"), "expected a string, got "+kind(d))
	case !assetData.MatchString(s):
		is.add(joinLoc(loc, "data_base64"), "expected standard base64 with no data: prefix")
	}
	out = append(out, member{"data_base64", d})
	for _, m := range o {
		switch m.key {
		case "type", "format", "data_base64":
		default:
			is.add(joinLoc(loc, m.key), "unknown member")
		}
	}
	return out
}

// describe is a value as a message quotes it: a short JSON text.
func describe(v any) string {
	s := string(httpxJSON.encode(v))
	if utf8.RuneCountInString(s) > 40 {
		r := []rune(s)
		s = string(r[:37]) + "..."
	}
	return s
}
