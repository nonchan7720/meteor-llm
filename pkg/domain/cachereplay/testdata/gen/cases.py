"""The cases of gen.py: what the fake provider streams on the first call of each case (the miss LiteLLM stores),
and, for a few, a change to what LiteLLM stored before the second call (the hit) replays it."""

CHAT_ID = "chatcmpl-up1"


def _text(*pieces, finish="stop", role=True):
    """A one-choice stream: the role, the pieces of content, the finish."""
    out = [[{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": None}]] if role else []
    out += [[{"index": 0, "delta": {"content": p}, "finish_reason": None}] for p in pieces]
    out.append([{"index": 0, "delta": {}, "finish_reason": finish}])
    return out


def _tool_call(index, call_id, name, arguments):
    return [
        [{"index": 0, "delta": {"tool_calls": [{"index": index, "id": call_id, "type": "function",
                                                  "function": {"name": name, "arguments": ""}}]},
          "finish_reason": None}],
        [{"index": 0, "delta": {"tool_calls": [{"index": index, "function": {"arguments": arguments}}]},
          "finish_reason": None}],
    ]


USAGE = {"prompt_tokens": 12, "completion_tokens": 7, "total_tokens": 19}
USAGE_DETAILED = {
    "prompt_tokens": 40, "completion_tokens": 30, "total_tokens": 70,
    "prompt_tokens_details": {"cached_tokens": 16, "audio_tokens": 0},
    "completion_tokens_details": {"reasoning_tokens": 12, "audio_tokens": 0,
                                  "accepted_prediction_tokens": 0, "rejected_prediction_tokens": 0},
}


def _set_created(stored):
    stored["created"] = 1700000000


def _drop_fingerprint(stored):
    stored.pop("system_fingerprint", None)


def _whitespace_only(stored):
    stored["choices"][0]["message"]["content"] = "  \n\t "


def _empty_content_with_tools(stored):
    stored["choices"][0]["message"]["content"] = ""


def _logprobs(stored):
    stored["choices"][0]["logprobs"] = {"content": [
        {"token": "Hi", "bytes": [72, 105], "logprob": -0.1, "top_logprobs": []},
        {"token": " there", "bytes": [32, 116, 104, 101, 114, 101], "logprob": -0.2, "top_logprobs": []}],
        "refusal": None}


def _thinking_blocks(stored):
    message = stored["choices"][0]["message"]
    message["reasoning_content"] = "Let me think."
    message["thinking_blocks"] = [{"type": "thinking", "thinking": "Let me think.", "signature": "sig=="}]
    message["provider_specific_fields"] = {"citations": None, "thinking_blocks": None}


def _function_call(stored):
    choice = stored["choices"][0]
    choice["finish_reason"] = "function_call"
    choice["message"]["content"] = None
    choice["message"]["function_call"] = {"arguments": '{"a":1}', "name": "legacy"}


def _cache_usage(stored):
    stored["usage"] = {
        "completion_tokens": 9, "prompt_tokens": 120, "total_tokens": 129,
        "completion_tokens_details": {"accepted_prediction_tokens": None, "audio_tokens": None,
                                      "reasoning_tokens": 0, "rejected_prediction_tokens": None,
                                      "text_tokens": 9, "image_tokens": None, "video_tokens": None},
        "prompt_tokens_details": {"audio_tokens": None, "cached_tokens": 100, "text_tokens": 20,
                                  "image_tokens": None, "video_tokens": None, "cache_creation_tokens": 0},
        "cache_creation_input_tokens": 0, "cache_read_input_tokens": 100,
        "server_tool_use": None, "cost": 0.0001,
    }


def _mixed_finish(stored):
    stored["choices"][1]["finish_reason"] = "length"
    stored["choices"][1]["message"]["tool_calls"] = [
        {"function": {"arguments": "{}", "name": "f"}, "id": "call_m", "type": "function"}]


def _extra_message_fields(stored):
    message = stored["choices"][0]["message"]
    message["refusal"] = None
    message["audio"] = None
    message["images"] = []
    message["provider_specific_fields"] = {"refusal": None, "custom": "kept"}


# A change to a stored response writes its fields in the order LiteLLM stores them (its models' field order).

# Each chat case: the chunks of choices the provider streams (one list of choices per chunk), the usage chunk it
# ends with (None for none), fields every chunk carries besides the usual, and a change to the stored response.
CHAT_CASES = [
    {"name": "text", "chunks": _text("Hello", " world, this", " is a test."), "usage": USAGE},
    {"name": "whitespace", "chunks": _text("  leading and", "  trailing  \n\nnew", " paragraph\tTab  "), "usage": USAGE},
    {"name": "unicode", "chunks": _text("こんにちは世界", "、絵文字 🎉 ", "done"), "usage": USAGE},
    {"name": "unicode_space", "chunks": _text("全角\u3000空白", "\u00a0nbsp\u2003em space\x1c sep"), "usage": USAGE},
    {"name": "single_word", "chunks": _text("Yes"), "usage": USAGE},
    {"name": "whitespace_only", "chunks": _text("ok"), "usage": USAGE, "mutate": _whitespace_only},
    {"name": "length", "chunks": _text("The answer is", " cut", finish="length"), "usage": USAGE},
    {"name": "detailed_usage", "chunks": _text("Cached", " prompt."), "usage": USAGE_DETAILED},
    {"name": "no_fingerprint", "chunks": _text("No", " fingerprint."), "usage": USAGE, "mutate": _drop_fingerprint},
    {"name": "created_stored", "chunks": _text("Created", " is stored."), "usage": USAGE, "mutate": _set_created},
    {"name": "service_tier", "chunks": _text("Tiered."), "usage": USAGE, "extra": {"service_tier": "default"}},
    {
        "name": "tool_calls",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "content": None}, "finish_reason": None}]]
        + _tool_call(0, "call_a", "get_weather", '{"city": "Tokyo"}')
        + _tool_call(1, "call_b", "get_time", '{"zone": "Asia/Tokyo"}')
        + [[{"index": 0, "delta": {}, "finish_reason": "tool_calls"}]],
        "usage": USAGE,
    },
    {
        "name": "text_and_tool_call",
        "chunks": _text("Let me check", " the weather.", finish=None)[:-1]
        + _tool_call(0, "call_c", "get_weather", '{"city":"Paris"}')
        + [[{"index": 0, "delta": {}, "finish_reason": "tool_calls"}]],
        "usage": USAGE,
    },
    {
        "name": "empty_content_tool_call",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": None}]]
        + _tool_call(0, "call_d", "lookup", "{}")
        + [[{"index": 0, "delta": {}, "finish_reason": "tool_calls"}]],
        "usage": USAGE,
        "mutate": _empty_content_with_tools,
    },
    {
        "name": "reasoning",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "reasoning_content": "Think"}, "finish_reason": None}],
                   [{"index": 0, "delta": {"reasoning_content": "ing hard."}, "finish_reason": None}]]
        + _text("The answer", " is 4.", role=False),
        "usage": USAGE_DETAILED,
    },
    {
        "name": "reasoning_tool_call",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "reasoning_content": "Need a tool."},
                     "finish_reason": None}]]
        + _tool_call(0, "call_e", "search", '{"q":"x"}')
        + [[{"index": 0, "delta": {}, "finish_reason": "tool_calls"}]],
        "usage": USAGE,
    },
    {
        "name": "reasoning_only",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "reasoning_content": "Only thoughts."},
                     "finish_reason": None}],
                   [{"index": 0, "delta": {}, "finish_reason": "stop"}]],
        "usage": USAGE,
    },
    {
        "name": "logprobs",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": None, "logprobs": None}],
                   [{"index": 0, "delta": {"content": "Hi"}, "finish_reason": None,
                     "logprobs": {"content": [{"token": "Hi", "logprob": -0.1, "bytes": [72, 105], "top_logprobs": []}],
                                  "refusal": None}}],
                   [{"index": 0, "delta": {"content": " there"}, "finish_reason": None,
                     "logprobs": {"content": [{"token": " there", "logprob": -0.2, "bytes": [32, 116, 104, 101, 114, 101],
                                               "top_logprobs": []}], "refusal": None}}],
                   [{"index": 0, "delta": {}, "finish_reason": "stop", "logprobs": None}]],
        "usage": USAGE,
    },
    {
        "name": "annotations",
        "chunks": _text("See", " the docs.", finish=None)[:-1]
        + [[{"index": 0, "delta": {"annotations": [{"type": "url_citation", "url_citation": {
            "start_index": 0, "end_index": 3, "title": "Docs", "url": "https://example.com/docs"}}]},
             "finish_reason": None}],
           [{"index": 0, "delta": {}, "finish_reason": "stop"}]],
        "usage": USAGE,
    },
    {"name": "logprobs_stored", "chunks": _text("Hi", " there"), "usage": USAGE, "mutate": _logprobs},
    {"name": "thinking_blocks", "chunks": _text("Answer."), "usage": USAGE, "mutate": _thinking_blocks},
    {"name": "function_call", "chunks": _text("x"), "usage": USAGE, "mutate": _function_call},
    {"name": "cache_usage", "chunks": _text("Cache", " read."), "usage": USAGE, "mutate": _cache_usage},
    {"name": "extra_message_fields", "chunks": _text("Extra."), "usage": USAGE, "mutate": _extra_message_fields},
    {
        "name": "two_choices",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "content": ""}, "finish_reason": None}],
                   [{"index": 1, "delta": {"role": "assistant", "content": ""}, "finish_reason": None}],
                   [{"index": 0, "delta": {"content": "First answer."}, "finish_reason": None}],
                   [{"index": 1, "delta": {"content": "Second one."}, "finish_reason": None}],
                   [{"index": 0, "delta": {}, "finish_reason": "stop"}],
                   [{"index": 1, "delta": {}, "finish_reason": "length"}]],
        "usage": USAGE,
    },
    {
        "name": "two_choices_mixed",
        "chunks": [[{"index": 0, "delta": {"role": "assistant", "content": "One."}, "finish_reason": None}],
                   [{"index": 1, "delta": {"role": "assistant", "content": "Two."}, "finish_reason": None}],
                   [{"index": 0, "delta": {}, "finish_reason": "stop"}],
                   [{"index": 1, "delta": {}, "finish_reason": "stop"}]],
        "usage": USAGE,
        "mutate": _mixed_finish,
    },
]

RESPONSE_ID = "resp_up1"


def _incomplete(stored):
    stored["status"] = "incomplete"
    stored["incomplete_details"] = {"reason": "max_output_tokens"}


def _nulls(stored):
    stored["text"] = {"format": {"type": "text"}, "verbosity": None}
    stored["metadata"] = {"k": None}
    stored["instructions"] = "Be brief."
    stored["error"] = None
    stored["tool_choice"] = {"name": "f", "type": "function"}
    stored["tools"] = [{"name": "f", "parameters": {"type": "object", "properties": {}, "default": None},
                        "strict": False, "type": "function", "defer_loading": None, "description": None}]
    stored["output"][0]["content"][0]["annotations"] = [
        {"file_id": "f1", "filename": "a.txt", "index": 0, "type": "file_citation"}]

_RESPONSE_BASE = {
    "id": RESPONSE_ID,
    "object": "response",
    "created_at": 1700000100,
    "status": "completed",
    "background": False,
    "error": None,
    "incomplete_details": None,
    "instructions": None,
    "max_output_tokens": None,
    "model": "gpt-4o-2024-08-06",
    "parallel_tool_calls": True,
    "previous_response_id": None,
    "reasoning": {"effort": None, "summary": None},
    "service_tier": "default",
    "store": True,
    "temperature": 1.0,
    "text": {"format": {"type": "text"}, "verbosity": "medium"},
    "tool_choice": "auto",
    "tools": [],
    "top_p": 1.0,
    "truncation": "disabled",
    "usage": {"input_tokens": 11, "input_tokens_details": {"cached_tokens": 0}, "output_tokens": 9,
              "output_tokens_details": {"reasoning_tokens": 0}, "total_tokens": 20},
    "user": None,
    "metadata": {},
    "conversation": None,
    "max_tool_calls": None,
    "prompt": None,
    "prompt_cache_key": None,
    "safety_identifier": None,
    "top_logprobs": 0,
}


def _message(item_id, text, annotations=(), logprobs=None):
    part = {"type": "output_text", "text": text, "annotations": list(annotations)}
    if logprobs is not None:
        part["logprobs"] = logprobs
    return {"id": item_id, "type": "message", "status": "completed", "role": "assistant", "content": [part]}


def _function_call(item_id, call_id, name, arguments):
    return {"id": item_id, "type": "function_call", "status": "completed", "call_id": call_id, "name": name,
            "arguments": arguments}


def _response(output, **fields):
    return {**_RESPONSE_BASE, "output": output, **fields}


# Each Responses case: the response the provider's response.completed event carries.
RESPONSES_CASES = [
    {"name": "text", "response": _response([_message("msg_1", "answer number five")])},
    {"name": "unicode", "response": _response([_message("msg_2", "こんにちは、世界！🎉 絵文字も")])},
    {"name": "short", "response": _response([_message("msg_3", "Hi")])},
    {"name": "exact_chunks", "response": _response([_message("msg_4", "abcdefghij")])},
    {"name": "empty_text", "response": _response([_message("msg_5", "")])},
    {
        "name": "annotations",
        "response": _response([_message("msg_6", "See the docs.", annotations=[
            {"type": "url_citation", "start_index": 4, "end_index": 12, "title": "Docs",
             "url": "https://example.com/docs"}], logprobs=[])]),
    },
    {
        "name": "refusal",
        "response": _response([{"id": "msg_7", "type": "message", "status": "completed", "role": "assistant",
                                "content": [{"type": "refusal", "refusal": "I can't help with that."}]}]),
    },
    {
        "name": "function_call",
        "response": _response([_function_call("fc_1", "call_1", "get_weather", '{"city":"Tokyo","unit":"c"}')],
                              tools=[{"type": "function", "name": "get_weather", "description": None,
                                      "parameters": {"type": "object", "properties": {}}, "strict": True}]),
    },
    {
        "name": "two_function_calls",
        "response": _response([_function_call("fc_2", "call_2", "a", "{}"),
                               _function_call("fc_3", "call_3", "b", '{"x":1}')]),
    },
    {
        "name": "custom_tool_call",
        "response": _response([{"id": "ctc_1", "type": "custom_tool_call", "status": "completed", "call_id": "call_4",
                                "name": "code_exec", "input": "print('hello world')"}]),
    },
    {
        "name": "reasoning",
        "response": _response([
            {"id": "rs_1", "type": "reasoning", "summary": [
                {"type": "summary_text", "text": "Thinking about the question."},
                {"type": "summary_text", "text": "Then answering."}]},
            _message("msg_8", "The answer is 4."),
        ], reasoning={"effort": "medium", "summary": "auto"},
            usage={"input_tokens": 20, "input_tokens_details": {"cached_tokens": 8}, "output_tokens": 50,
                   "output_tokens_details": {"reasoning_tokens": 32}, "total_tokens": 70}),
    },
    {
        "name": "reasoning_encrypted",
        "response": _response([
            {"id": "rs_2", "type": "reasoning", "summary": [], "encrypted_content": "gAAAAABencrypted=="},
            _message("msg_9", "Done."),
        ]),
    },
    {
        "name": "message_and_function_call",
        "response": _response([_message("msg_10", "Calling a tool."),
                               _function_call("fc_4", "call_5", "lookup", '{"id":42}')]),
    },
    {"name": "incomplete", "response": _response([_message("msg_12", "Cut sho")]), "mutate": _incomplete},
    {"name": "nulls", "response": _response([_message("msg_13", "Nulls.")]), "mutate": _nulls},
    {
        "name": "two_parts",
        "response": _response([{"id": "msg_11", "type": "message", "status": "completed", "role": "assistant",
                                "content": [{"type": "output_text", "text": "Part one.", "annotations": []},
                                            {"type": "output_text", "text": "Part two.", "annotations": []}]}]),
    },
]

MESSAGE_ID = "msg_01up"


def _sse(event, data):
    import json

    return f"event: {event}\ndata: {json.dumps(data)}\n\n"


def _message_start(usage=None, **extra):
    return _sse("message_start", {"type": "message_start", "message": {
        "id": MESSAGE_ID, "type": "message", "role": "assistant", "model": "claude-sonnet-4-5-20250929",
        "content": [], "stop_reason": None, "stop_sequence": None,
        "usage": usage or {"input_tokens": 10, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
                           "output_tokens": 1}, **extra}})


def _message_end(stop_reason="end_turn", output_tokens=5):
    return [
        _sse("message_delta", {"type": "message_delta", "delta": {"stop_reason": stop_reason, "stop_sequence": None},
                               "usage": {"output_tokens": output_tokens}}),
        _sse("message_stop", {"type": "message_stop"}),
    ]


def _text_block(index, *pieces):
    return [_sse("content_block_start", {"type": "content_block_start", "index": index,
                                         "content_block": {"type": "text", "text": ""}})] + [
        _sse("content_block_delta", {"type": "content_block_delta", "index": index,
                                     "delta": {"type": "text_delta", "text": p}}) for p in pieces] + [
        _sse("content_block_stop", {"type": "content_block_stop", "index": index})]


# Each Messages case: the server-sent events the provider streams.
MESSAGES_CASES = [
    {"name": "text", "events": [_message_start(), _sse("ping", {"type": "ping"})]
     + _text_block(0, "Hello", " there!") + _message_end()},
    {"name": "unicode", "events": [_message_start()] + _text_block(0, "こんにちは", "🎉") + _message_end()},
    {"name": "ping_first", "events": [_sse("ping", {"type": "ping"}), _message_start()] + _text_block(0, "Pong.")
     + _message_end()},
    {
        "name": "message_start_escapes",
        "events": [_message_start(usage={"input_tokens": 10, "output_tokens": 1, "speed": 1e-05, "ratio": 2.50},
                                  container={"id": "cont_é", "note": "日本\u2028語"})]
        + _text_block(0, "Ok.") + _message_end(),
    },
    {
        "name": "tool_use",
        "events": [_message_start()] + _text_block(0, "Checking.") + [
            _sse("content_block_start", {"type": "content_block_start", "index": 1, "content_block": {
                "type": "tool_use", "id": "toolu_01", "name": "get_weather", "input": {}}}),
            _sse("content_block_delta", {"type": "content_block_delta", "index": 1,
                                         "delta": {"type": "input_json_delta", "partial_json": ""}}),
            _sse("content_block_delta", {"type": "content_block_delta", "index": 1,
                                         "delta": {"type": "input_json_delta", "partial_json": '{"city": "Tokyo"}'}}),
            _sse("content_block_stop", {"type": "content_block_stop", "index": 1}),
        ] + _message_end("tool_use", 20),
    },
    {
        "name": "thinking",
        "events": [_message_start()] + [
            _sse("content_block_start", {"type": "content_block_start", "index": 0,
                                         "content_block": {"type": "thinking", "thinking": "", "signature": ""}}),
            _sse("content_block_delta", {"type": "content_block_delta", "index": 0,
                                         "delta": {"type": "thinking_delta", "thinking": "Let me think."}}),
            _sse("content_block_delta", {"type": "content_block_delta", "index": 0,
                                         "delta": {"type": "signature_delta", "signature": "sig=="}}),
            _sse("content_block_stop", {"type": "content_block_stop", "index": 0}),
        ] + _text_block(1, "Four.") + _message_end(),
    },
]
