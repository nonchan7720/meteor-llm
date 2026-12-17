package responsesbridge

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// JSON mode while streaming (ModelResponseIterator._handle_json_mode_chunk and its helpers): the
// json_tool_call tool's input streams as message text. With a schema, the input is held until its
// first key shows whether it is the answer itself (streamed as it arrives, its closing brace held
// back so later blocks can join it) or an envelope (unwrapped when the block ends); prose written
// before the tool is held and dropped once the tool is called.

const (
	verdictUndecided   = "undecided"
	verdictPassThrough = "pass_through"
	verdictHold        = "hold"
	// undecidedPrefixLimit is _UNDECIDED_PREFIX_LIMIT.
	undecidedPrefixLimit = 4096
)

var (
	firstObjectKey     = regexp.MustCompile(`^\s*\{\s*"((?:[^"\\]|\\.)*)"\s*:`)
	objectKeyPrefix    = regexp.MustCompile(`^\s*(?:\{\s*(?:"(?:[^"\\]|\\.)*\\?(?:"\s*)?)?)?$`)
	firstNameValue     = regexp.MustCompile(`^\s*\{\s*"(?:name|tool_name)"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	nameValuePrefix    = regexp.MustCompile(`^\s*\{\s*"(?:name|tool_name)"\s*:\s*(?:"(?:[^"\\]|\\.)*\\?)?$`)
	stringValueThenKey = regexp.MustCompile(`^"(?:[^"\\]|\\.)*"\s*,\s*"((?:[^"\\]|\\.)*)"\s*:`)
	labelThenKey       = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"\s*,\s*"((?:[^"\\]|\\.)*)"\s*:\s*`)
	leadingLabels      = regexp.MustCompile(`^(?:"(?:[^"\\]|\\.)*"\s*,\s*"(?:[^"\\]|\\.)*"\s*:\s*)*`)
	closedString       = regexp.MustCompile(`^"((?:[^"\\]|\\.)*)"`)
)

// keyAfterAStringVerdict is _key_after_a_string_verdict.
func keyAfterAStringVerdict(valueStart string, schema *answerSchema) string {
	next := stringValueThenKey.FindStringSubmatch(valueStart)
	switch {
	case next == nil:
		return verdictUndecided
	case schema.declared[next[1]]:
		return verdictPassThrough
	}
	return verdictHold
}

func isALabel(text string, schema *answerSchema) bool {
	return schema.declared[text] || text == responseFormatToolName
}

// labelVerdict is _label_verdict.
func labelVerdict(label, nextKey string, schema *answerSchema) string {
	switch {
	case isALabel(label, schema):
		return verdictHold
	case schema.declared[nextKey]:
		return verdictPassThrough
	}
	return verdictUndecided
}

// leadingLabelsVerdict is _leading_labels_verdict.
func leadingLabelsVerdict(valueStart string, schema *answerSchema) string {
	lastValueStart := valueStart[leadingLabels.FindStringIndex(valueStart)[1]:]
	labelled := valueStart[:len(valueStart)-len(lastValueStart)]
	for _, pair := range labelThenKey.FindAllStringSubmatch(labelled, -1) {
		if verdict := labelVerdict(pair[1], pair[2], schema); verdict != verdictUndecided {
			return verdict
		}
	}
	if last := closedString.FindStringSubmatch(lastValueStart); last != nil && isALabel(last[1], schema) {
		return verdictHold
	}
	if lastValueStart == "" || strings.HasPrefix(lastValueStart, `"`) {
		return verdictUndecided
	}
	return verdictPassThrough
}

// firstValueVerdict is _first_value_verdict.
func firstValueVerdict(afterFirstKey string, schema *answerSchema) string {
	valueStart := strings.TrimLeftFunc(afterFirstKey, unicode.IsSpace)
	switch {
	case valueStart == "":
		return verdictUndecided
	case strings.HasPrefix(valueStart, `"`):
		if len(schema.required) > 0 {
			return keyAfterAStringVerdict(valueStart, schema)
		}
		return leadingLabelsVerdict(valueStart, schema)
	case strings.HasPrefix(valueStart, "{") && !schema.acceptsLoneUndeclaredKey():
		return verdictHold
	}
	return verdictPassThrough
}

// prefixVerdict is _prefix_verdict: whether the json tool input written so far is the answer
// itself (pass_through), an envelope around it (hold), or cannot tell yet.
func prefixVerdict(buffered string, schema *answerSchema) string {
	firstKey := firstObjectKey.FindStringSubmatchIndex(buffered)
	if firstKey == nil {
		if objectKeyPrefix.MatchString(buffered) {
			return verdictUndecided
		}
		return verdictPassThrough
	}
	key := buffered[firstKey[2]:firstKey[3]]
	if key == "name" || key == "tool_name" {
		firstValue := firstNameValue.FindStringSubmatch(buffered)
		if firstValue != nil && firstValue[1] == responseFormatToolName {
			return verdictHold
		}
		if firstValue == nil && nameValuePrefix.MatchString(buffered) {
			return verdictUndecided
		}
	}
	if key == "values" && !schema.declared["values"] {
		return verdictHold
	}
	if schema.declared[key] || len(schema.declared) == 0 {
		return verdictPassThrough
	}
	return firstValueVerdict(buffered[firstKey[1]:], schema)
}

// envelopeVerdict is _envelope_verdict.
func envelopeVerdict(buffered string, schema *answerSchema) string {
	verdict := prefixVerdict(buffered, schema)
	if verdict == verdictUndecided && utf8.RuneCountInString(buffered) > undecidedPrefixLimit {
		return verdictHold
	}
	return verdict
}

// unwrappedValuesAnswer is _unwrapped_values_answer.
func unwrappedValuesAnswer(arguments string) string {
	payload := answerObject(arguments)
	if payload == nil || payload["values"] == nil {
		return arguments
	}
	return pytext.Dumps(payload["values"])
}

// heldAnswer is _held_answer.
func heldAnswer(held string, schema *answerSchema) string {
	payload := answerObject(held)
	if payload == nil {
		return held
	}
	contents, ok := envelopeContents(payload, schema, responseFormatToolName)
	if !ok {
		return held
	}
	return answerJSON(contents)
}

// splitAnswerText is _split_answer_text.
func splitAnswerText(blocks []string, schema *answerSchema) string {
	if answer := splitAnswer(blocks, schema); answer != nil {
		return answerJSON(answer)
	}
	var b strings.Builder
	for _, block := range blocks {
		b.WriteString(heldAnswer(block, schema))
	}
	return b.String()
}

// partialAnswer is partial_response_format_answer: an object whose keys the schema all declares.
func partialAnswer(encoded string, schema *answerSchema) map[string]any {
	block := answerObject(encoded)
	if block == nil {
		return nil
	}
	for k := range block {
		if !schema.declared[k] {
			return nil
		}
	}
	return block
}

// namesAProperty is names_a_response_format_property.
func namesAProperty(encoded string, schema *answerSchema) bool {
	for _, v := range answerObject(encoded) {
		if s, ok := v.(string); ok && schema.declared[s] {
			return true
		}
	}
	return false
}

// handleJSONModeChunk is _handle_json_mode_chunk: the json tool's fragments become text.
func (p *chunkParser) handleJSONModeChunk(text string, tool *toolCallDelta) (string, *toolCallDelta) {
	if !p.ctx.jsonMode || tool == nil {
		return text, tool
	}
	if tool.hasID {
		p.isResponseFormatTool = tool.name == responseFormatToolName
		if p.isResponseFormatTool {
			p.toolIndex--
		}
	}
	if !p.isResponseFormatTool {
		return text, tool
	}
	p.convertedResponseFormatTool = true
	if p.ctx.answerSchema != nil {
		return p.streamResponseFormatFragment(tool, p.ctx.answerSchema), nil
	}
	return p.streamSchemalessFragment(tool), nil
}

// streamSchemalessFragment is _stream_schemaless_fragment.
func (p *chunkParser) streamSchemalessFragment(tool *toolCallDelta) string {
	fragment := tool.arguments
	if tool.hasID {
		p.schemalessInputStarted = false
	}
	firstPiece := !p.schemalessInputStarted
	p.schemalessInputStarted = p.schemalessInputStarted || strings.TrimSpace(fragment) != ""
	if firstPiece {
		return unwrappedValuesAnswer(fragment)
	}
	return fragment
}

// streamResponseFormatFragment is _stream_response_format_fragment.
func (p *chunkParser) streamResponseFormatFragment(tool *toolCallDelta, schema *answerSchema) string {
	if tool.hasID {
		p.responseFormatBuffer.Reset()
		p.responseFormatVerdict = verdictUndecided
		if len(p.splitAnswerBlocks) > 0 || p.streamedAnswerKeys != nil {
			p.responseFormatVerdict = verdictHold
		}
		return ""
	}
	fragment := tool.arguments
	p.responseFormatBuffer.WriteString(fragment)
	switch p.responseFormatVerdict {
	case verdictPassThrough:
		return p.withholdAnswerClose(fragment)
	case verdictHold:
		return ""
	}
	buffered := p.responseFormatBuffer.String()
	p.responseFormatVerdict = envelopeVerdict(buffered, schema)
	if p.responseFormatVerdict == verdictPassThrough {
		return p.withholdAnswerClose(buffered)
	}
	return ""
}

// holdProse is _hold_prose.
func (p *chunkParser) holdProse(text string) string {
	if !p.ctx.jsonMode || p.ctx.answerSchema == nil {
		return text
	}
	p.heldProse += text
	return ""
}

// settleHeldProse is _settle_held_prose: prose held before a tool call goes out ahead of a client
// tool and is dropped before the json tool.
func (p *chunkParser) settleHeldProse(tool *toolCallDelta) string {
	if tool == nil || !tool.hasID || p.currentBlockType != "tool_use" {
		return ""
	}
	held := p.heldProse
	p.heldProse = ""
	if tool.name == responseFormatToolName {
		return ""
	}
	return held
}

// releaseHeldProse is _release_held_prose.
func (p *chunkParser) releaseHeldProse() string {
	held := p.heldProse
	p.heldProse = ""
	if p.convertedResponseFormatTool {
		return ""
	}
	return held
}

// withholdAnswerClose is _withhold_answer_close: a streamed answer's closing brace is held back.
func (p *chunkParser) withholdAnswerClose(text string) string {
	pending := p.withheldAnswerClose + text
	body := strings.TrimRightFunc(pending, unicode.IsSpace)
	cut := len(pending)
	if strings.HasSuffix(body, "}") {
		cut = len(body) - 1
	}
	p.withheldAnswerClose = pending[cut:]
	return pending[:cut]
}

// releaseAnswerClose is _release_answer_close.
func (p *chunkParser) releaseAnswerClose() string {
	closing := p.withheldAnswerClose
	p.withheldAnswerClose = ""
	p.streamedAnswerKeys = nil
	return closing
}

// joinStreamedAnswer is _join_streamed_answer: the fields of a later block that only adds keys to
// the streamed answer; ok is false when it cannot join it.
func (p *chunkParser) joinStreamedAnswer(held string, schema *answerSchema) (string, bool) {
	streamed := p.streamedAnswerKeys
	fields := partialAnswer(held, schema)
	if streamed == nil || fields == nil {
		return "", false
	}
	for k := range fields {
		if streamed[k] {
			return "", false
		}
	}
	joined := map[string]bool{}
	for k := range streamed {
		joined[k] = true
	}
	for k := range fields {
		joined[k] = true
	}
	p.streamedAnswerKeys = joined
	if len(fields) == 0 {
		return "", true
	}
	separator := ""
	if len(streamed) > 0 {
		separator = ", "
	}
	encoded := answerJSON(fields)
	return separator + encoded[1:len(encoded)-1], true
}

// flushResponseFormatBuffer is _flush_response_format_buffer: what the json tool's block leaves to
// send when it ends.
func (p *chunkParser) flushResponseFormatBuffer() string {
	schema := p.ctx.answerSchema
	if schema == nil {
		return ""
	}
	held := p.responseFormatBuffer.String()
	verdict := p.responseFormatVerdict
	p.responseFormatBuffer.Reset()
	p.responseFormatVerdict = verdictUndecided
	if verdict == verdictPassThrough {
		answer := partialAnswer(held, schema)
		if answer == nil {
			return p.releaseAnswerClose()
		}
		keys := map[string]bool{}
		for k := range answer {
			keys[k] = true
		}
		p.streamedAnswerKeys = keys
		return ""
	}
	if joined, ok := p.joinStreamedAnswer(held, schema); ok {
		return joined
	}
	released := p.releaseAnswerClose()
	if len(p.splitAnswerBlocks) > 0 || namesAProperty(held, schema) {
		p.splitAnswerBlocks = append(p.splitAnswerBlocks, held)
		return released
	}
	if held == "" {
		return released
	}
	return released + heldAnswer(held, schema)
}

// drainSplitAnswerBlocks is _drain_split_answer_blocks.
func (p *chunkParser) drainSplitAnswerBlocks() string {
	blocks := p.splitAnswerBlocks
	p.splitAnswerBlocks = nil
	if p.ctx.answerSchema == nil || len(blocks) == 0 {
		return ""
	}
	return splitAnswerText(blocks, p.ctx.answerSchema)
}
