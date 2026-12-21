//go:build compat

package compat_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Upstream replies, as OpenAI's Responses API and Anthropic's Messages API send them.

const openAIText = `{"id":"resp_up_1","object":"response","created_at":1765000000,"status":"completed","background":false,"error":null,"incomplete_details":null,"instructions":null,"max_output_tokens":null,"model":"gpt-upstream","output":[{"id":"msg_up_1","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"Hello from upstream."}],"role":"assistant"}],"parallel_tool_calls":true,"previous_response_id":null,"reasoning":{"effort":null,"summary":null},"service_tier":"default","store":true,"temperature":1.0,"text":{"format":{"type":"text"},"verbosity":"medium"},"tool_choice":"auto","tools":[],"top_p":1.0,"truncation":"disabled","usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":17},"user":null,"metadata":{}}`

const openAIFunctionCall = `{"id":"resp_up_2","object":"response","created_at":1765000000,"status":"completed","background":false,"error":null,"incomplete_details":null,"instructions":null,"max_output_tokens":null,"model":"gpt-upstream","output":[{"id":"fc_up_1","type":"function_call","status":"completed","arguments":"{\"city\":\"Tokyo\"}","call_id":"call_up_1","name":"get_weather"}],"parallel_tool_calls":true,"previous_response_id":null,"reasoning":{"effort":null,"summary":null},"service_tier":"default","store":true,"temperature":1.0,"text":{"format":{"type":"text"},"verbosity":"medium"},"tool_choice":"auto","tools":[{"type":"function","description":"Get the weather","name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]},"strict":false}],"top_p":1.0,"truncation":"disabled","usage":{"input_tokens":40,"input_tokens_details":{"cached_tokens":0},"output_tokens":15,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":55},"user":null,"metadata":{}}`

const openAIError400 = `{"error":{"message":"Invalid value for 'temperature': must be at most 2.","type":"invalid_request_error","param":"temperature","code":"invalid_value"}}`

// openAIStream is a streamed text answer.
var openAIStream = sse(
	`response.created`, `{"type":"response.created","sequence_number":0,"response":{"id":"resp_up_3","object":"response","created_at":1765000000,"status":"in_progress","background":false,"error":null,"incomplete_details":null,"instructions":null,"max_output_tokens":null,"model":"gpt-upstream","output":[],"parallel_tool_calls":true,"previous_response_id":null,"reasoning":{"effort":null,"summary":null},"service_tier":"auto","store":true,"temperature":1.0,"text":{"format":{"type":"text"},"verbosity":"medium"},"tool_choice":"auto","tools":[],"top_p":1.0,"truncation":"disabled","usage":null,"user":null,"metadata":{}}}`,
	`response.in_progress`, `{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_up_3","object":"response","created_at":1765000000,"status":"in_progress","background":false,"error":null,"incomplete_details":null,"instructions":null,"max_output_tokens":null,"model":"gpt-upstream","output":[],"parallel_tool_calls":true,"previous_response_id":null,"reasoning":{"effort":null,"summary":null},"service_tier":"auto","store":true,"temperature":1.0,"text":{"format":{"type":"text"},"verbosity":"medium"},"tool_choice":"auto","tools":[],"top_p":1.0,"truncation":"disabled","usage":null,"user":null,"metadata":{}}}`,
	`response.output_item.added`, `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg_up_3","type":"message","status":"in_progress","content":[],"role":"assistant"}}`,
	`response.content_part.added`, `{"type":"response.content_part.added","sequence_number":3,"item_id":"msg_up_3","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`,
	`response.output_text.delta`, `{"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_up_3","output_index":0,"content_index":0,"delta":"Hello","logprobs":[]}`,
	`response.output_text.delta`, `{"type":"response.output_text.delta","sequence_number":5,"item_id":"msg_up_3","output_index":0,"content_index":0,"delta":" from upstream.","logprobs":[]}`,
	`response.output_text.done`, `{"type":"response.output_text.done","sequence_number":6,"item_id":"msg_up_3","output_index":0,"content_index":0,"text":"Hello from upstream.","logprobs":[]}`,
	`response.content_part.done`, `{"type":"response.content_part.done","sequence_number":7,"item_id":"msg_up_3","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":"Hello from upstream."}}`,
	`response.output_item.done`, `{"type":"response.output_item.done","sequence_number":8,"output_index":0,"item":{"id":"msg_up_3","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"Hello from upstream."}],"role":"assistant"}}`,
	`response.completed`, `{"type":"response.completed","sequence_number":9,"response":{"id":"resp_up_3","object":"response","created_at":1765000000,"status":"completed","background":false,"error":null,"incomplete_details":null,"instructions":null,"max_output_tokens":null,"model":"gpt-upstream","output":[{"id":"msg_up_3","type":"message","status":"completed","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"Hello from upstream."}],"role":"assistant"}],"parallel_tool_calls":true,"previous_response_id":null,"reasoning":{"effort":null,"summary":null},"service_tier":"default","store":true,"temperature":1.0,"text":{"format":{"type":"text"},"verbosity":"medium"},"tool_choice":"auto","tools":[],"top_p":1.0,"truncation":"disabled","usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":17},"user":null,"metadata":{}}}`,
)

// openAIStreamFunctionCall is a streamed function call.
var openAIStreamFunctionCall = sse(
	`response.created`, `{"type":"response.created","sequence_number":0,"response":{"id":"resp_up_4","object":"response","created_at":1765000000,"status":"in_progress","model":"gpt-upstream","output":[],"usage":null}}`,
	`response.output_item.added`, `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_up_4","type":"function_call","status":"in_progress","arguments":"","call_id":"call_up_4","name":"get_weather"}}`,
	`response.function_call_arguments.delta`, `{"type":"response.function_call_arguments.delta","sequence_number":2,"item_id":"fc_up_4","output_index":0,"delta":"{\"city\":"}`,
	`response.function_call_arguments.delta`, `{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_up_4","output_index":0,"delta":"\"Tokyo\"}"}`,
	`response.function_call_arguments.done`, `{"type":"response.function_call_arguments.done","sequence_number":4,"item_id":"fc_up_4","output_index":0,"arguments":"{\"city\":\"Tokyo\"}"}`,
	`response.output_item.done`, `{"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"fc_up_4","type":"function_call","status":"completed","arguments":"{\"city\":\"Tokyo\"}","call_id":"call_up_4","name":"get_weather"}}`,
	`response.completed`, `{"type":"response.completed","sequence_number":6,"response":{"id":"resp_up_4","object":"response","created_at":1765000000,"status":"completed","model":"gpt-upstream","output":[{"id":"fc_up_4","type":"function_call","status":"completed","arguments":"{\"city\":\"Tokyo\"}","call_id":"call_up_4","name":"get_weather"}],"usage":{"input_tokens":40,"input_tokens_details":{"cached_tokens":0},"output_tokens":15,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":55}}}`,
)

const anthropicText = `{"id":"msg_up_1","type":"message","role":"assistant","model":"claude-upstream","content":[{"type":"text","text":"Hello from upstream."}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":5,"service_tier":"standard"}}`

const anthropicToolUse = `{"id":"msg_up_2","type":"message","role":"assistant","model":"claude-upstream","content":[{"type":"text","text":"Let me check."},{"type":"tool_use","id":"toolu_up_1","name":"get_weather","input":{"city":"Tokyo"}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":15,"service_tier":"standard"}}`

const anthropicError429 = `{"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}`

const anthropicError400 = `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 100000 > 64000, which is the maximum allowed number of output tokens for claude-upstream"}}`

// bedrockError400 is Bedrock's refusal of a field it does not take.
const bedrockError400 = `{"message":"Malformed input request: #: extraneous key [speed] is not permitted, please reformat your input and try again."}`

// bedrockErrorType is the header Bedrock names its error in.
func bedrockErrorType(code string) map[string]string {
	return map[string]string{"x-amzn-ErrorType": code + ":http://internal.amazon.com/coral/com.amazon.bedrock/"}
}

// anthropicStream is a streamed text answer.
var anthropicStream = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_up_3","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1,"service_tier":"standard"}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`ping`, `{"type": "ping"}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" from upstream."}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
	`message_stop`, `{"type":"message_stop"}`,
)

// anthropicStreamThought is a streamed answer that thinks before it answers.
var anthropicStreamThought = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_up_8","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me think"}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":" it over."}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmF0dXJl"}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`content_block_start`, `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello from upstream."}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":1}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":9}}`,
	`message_stop`, `{"type":"message_stop"}`,
)

// bedrockStreamInvocationMetrics is a streamed text answer from Bedrock, whose last chunk carries
// Bedrock's invocation metrics.
var bedrockStreamInvocationMetrics = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_5","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"cache_creation_input_tokens":4,"cache_read_input_tokens":8,"output_tokens":1}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
	`message_stop`, `{"type":"message_stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":12,"outputTokenCount":5,"invocationLatency":420,"firstByteLatency":180,"cacheReadInputTokenCount":8,"cacheWriteInputTokenCount":4}}`,
)

// anthropicStreamToolUse is a streamed tool call.
var anthropicStreamToolUse = sse(
	`message_start`, `{"type":"message_start","message":{"id":"msg_up_4","type":"message","role":"assistant","model":"claude-upstream","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1,"service_tier":"standard"}}}`,
	`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_up_4","name":"get_weather","input":{}}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\": "}}`,
	`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"Tokyo\"}"}}`,
	`content_block_stop`, `{"type":"content_block_stop","index":0}`,
	`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":15}}`,
	`message_stop`, `{"type":"message_stop"}`,
)

// sse writes event/data pairs as a stream.
func sse(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", pairs[i], pairs[i+1])
	}
	return b.String()
}

func jsonReply(body string) reply {
	return reply{Status: http.StatusOK, ContentType: "application/json", Body: body}
}

func streamReply(body string) reply {
	return reply{Status: http.StatusOK, ContentType: "text/event-stream", Body: body}
}

func errorReply(status int, body string, header map[string]string) reply {
	return reply{Status: status, ContentType: "application/json", Body: body, Header: header}
}

// Client request bodies.

const weatherToolOpenAI = `{"type":"function","name":"get_weather","description":"Get the weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}`

const weatherToolAnthropic = `{"name":"get_weather","description":"Get the weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}`

// converseText is Bedrock Converse's text answer.
const converseText = `{"output":{"message":{"role":"assistant","content":[{"text":"Hello from upstream."}]}},"stopReason":"end_turn",` +
	`"usage":{"inputTokens":12,"outputTokens":5,"totalTokens":17},"metrics":{"latencyMs":321}}`

// converseToolUse is Bedrock Converse's tool call.
const converseToolUse = `{"output":{"message":{"role":"assistant","content":[{"text":"Let me check."},` +
	`{"toolUse":{"toolUseId":"tooluse_up_1","name":"get_weather","input":{"city":"Tokyo"}}}]}},"stopReason":"tool_use",` +
	`"usage":{"inputTokens":40,"outputTokens":15,"totalTokens":55,"cacheReadInputTokens":8,"cacheWriteInputTokens":4},"metrics":{"latencyMs":400}}`

// converseStream is Bedrock ConverseStream's text answer, event by event.
var converseStream = sse(
	`messageStart`, `{"role":"assistant","p":"abc"}`,
	`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hello"},"p":"abcd"}`,
	`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":" from upstream."},"p":"ab"}`,
	`contentBlockStop`, `{"contentBlockIndex":0,"p":"abc"}`,
	`messageStop`, `{"stopReason":"end_turn","p":"a"}`,
	`metadata`, `{"usage":{"inputTokens":12,"outputTokens":5,"totalTokens":17},"metrics":{"latencyMs":321},"p":"ab"}`,
)

// converseStreamToolUse is Bedrock ConverseStream's tool call.
var converseStreamToolUse = sse(
	`messageStart`, `{"role":"assistant"}`,
	`contentBlockStart`, `{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"tooluse_up_2","name":"get_weather"}}}`,
	`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"{\"city\": "}}}`,
	`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"toolUse":{"input":"\"Tokyo\"}"}}}`,
	`contentBlockStop`, `{"contentBlockIndex":0}`,
	`messageStop`, `{"stopReason":"tool_use"}`,
	`metadata`, `{"usage":{"inputTokens":40,"outputTokens":15,"totalTokens":55},"metrics":{"latencyMs":400}}`,
)

// converseStreamThrottled is a ConverseStream Bedrock throttles after its first text.
var converseStreamThrottled = sse(
	`messageStart`, `{"role":"assistant"}`,
	`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
	`exception:throttlingException`, `{"message":"Too many tokens, please wait before trying again."}`,
)

// converseStreamErrorFrame ends with an error message (not an exception) of ConverseStream.
var converseStreamErrorFrame = sse(
	`messageStart`, `{"role":"assistant"}`,
	`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
	`error:InternalFailure`, `{"message":"internal failure"}`,
)

// The streams below break: the body ends inside an event, an event fails its checksum, or the
// connection is closed.
var (
	converseStreamTruncated = sse(
		`messageStart`, `{"role":"assistant"}`,
		`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
		`truncate`, `{"contentBlockIndex":0,"delta":{"text":"lo"}}`,
	)
	converseStreamCorrupt = sse(
		`messageStart`, `{"role":"assistant"}`,
		`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
		`corrupt`, `{"contentBlockIndex":0,"delta":{"text":"lo"}}`,
	)
	converseStreamStalled = sse(
		`messageStart`, `{"role":"assistant"}`,
		`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
		`stall`, `{}`,
		`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"lo"}}`,
	)
	converseStreamDropped = sse(
		`messageStart`, `{"role":"assistant"}`,
		`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
		`drop`, `{}`,
	)
)

// converseError400 is Bedrock Converse's refusal.
const converseError400 = `{"message":"The model returned the following errors: Malformed input request, please reformat your input and try again."}`

// bedrockStreamException is a stream Bedrock breaks off with an exception after the text, and
// bedrockStreamExceptionFirst one that fails before its first chunk.
var (
	bedrockStreamException = sse(
		`message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_6","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		`content_block_stop`, `{"type":"content_block_stop","index":0}`,
		`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`exception:serviceUnavailableException`, `{"message":"Bedrock is unavailable"}`,
	)
	bedrockStreamModelError = sse(
		`message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_7","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`exception:modelStreamErrorException`, `{"message":"x","originalStatusCode":500,"originalMessage":"boom"}`,
	)
	bedrockStreamUndecodable = sse(
		`message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_8","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		`garbage`, `not json`,
		`content_block_stop`, `{"type":"content_block_stop","index":0}`,
		`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`message_stop`, `{"type":"message_stop"}`,
	)
	bedrockStreamExceptionFirst = sse(
		`exception:throttlingException`, `{"message":"Too many requests"}`,
	)
)

// bedrockStreamBroken is bedrockStreamInvocationMetrics broken after its first text delta by the
// pseudo-event tail (stall, drop); bedrockStreamSlow pauses before each event, each pause within the
// timeout of claude-bedrock-timeout, all of them past it.
var (
	bedrockStreamStalled = bedrockStreamBroken("stall")
	bedrockStreamDropped = bedrockStreamBroken("drop")
	bedrockStreamSlow    = sse(
		`pause`, `{}`, `message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_9","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`pause`, `{}`, `content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`pause`, `{}`, `content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		`pause`, `{}`, `content_block_stop`, `{"type":"content_block_stop","index":0}`,
		`pause`, `{}`, `message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`pause`, `{}`, `message_stop`, `{"type":"message_stop"}`,
	)
)

func bedrockStreamBroken(tail string) string {
	return sse(
		`message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_9","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`,
		tail, `{}`,
		`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
		`content_block_stop`, `{"type":"content_block_stop","index":0}`,
		`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`message_stop`, `{"type":"message_stop"}`,
	)
}

// deepSchema is an object schema nested depth levels deep.
func deepSchema(depth int) string {
	return strings.Repeat(`{"type":"object","properties":{"a":`, depth) + `{"type":"string"}` + strings.Repeat(`}}`, depth)
}

// undecodableStream is a stream with a chunk of the given bytes after the first text delta.
func undecodableStream(chunk string) string {
	return sse(
		`message_start`, `{"type":"message_start","message":{"id":"msg_bdrk_8","type":"message","role":"assistant","model":"claude-3-haiku-20240307","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`,
		`content_block_start`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`content_block_delta`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`,
		`chunk`, chunk,
		`content_block_stop`, `{"type":"content_block_stop","index":0}`,
		`message_delta`, `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`message_stop`, `{"type":"message_stop"}`,
	)
}

// converseStreamWith is a ConverseStream with a contentBlockDelta event of the given payload (which
// may span lines) after the first text.
func converseStreamWith(payload string) string {
	return sse(
		`messageStart`, `{"role":"assistant"}`,
		`contentBlockDelta`, `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`,
		`contentBlockDelta`, strings.ReplaceAll(payload, "\n", "\ndata: "),
		`contentBlockStop`, `{"contentBlockIndex":0}`,
		`messageStop`, `{"stopReason":"end_turn"}`,
	)
}

// brokenStream is the first n events of a stream, then tail (a compat: pseudo-event), then the rest.
func brokenStream(stream string, n int, tail string) string {
	events := strings.Split(strings.TrimSpace(stream), "\n\n")
	return strings.Join(slices.Concat(events[:n], []string{tail}, events[n:]), "\n\n") + "\n\n"
}

// slowStream is a stream with a pause before each event: each shorter than the deployment's
// timeout, all together longer.
func slowStream(stream string, pause time.Duration) string {
	var out []string
	for ev := range strings.SplitSeq(strings.TrimSpace(stream), "\n\n") {
		out = append(out, "compat:stall "+pause.String(), ev)
	}
	return strings.Join(out, "\n\n") + "\n\n"
}
