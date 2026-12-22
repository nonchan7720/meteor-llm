"""The official SDKs against each proxy: native and translated calls, streams, tools and errors."""

import anthropic
import openai
import pytest

WEATHER_OPENAI = {
    "type": "function",
    "name": "get_weather",
    "description": "Get the weather",
    "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]},
}
WEATHER_ANTHROPIC = {
    "name": "get_weather",
    "description": "Get the weather",
    "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]},
}
TEXT = "Hello from upstream."


# --- OpenAI SDK, Responses API --------------------------------------------------------------------


def test_responses_text(oai, script):
    script("openai_text")
    resp = oai.responses.create(model="gpt-native", input="Say hello", instructions="Be brief")
    assert resp.output_text == TEXT
    assert resp.model == "gpt-native"
    assert resp.usage.input_tokens == 12 and resp.usage.output_tokens == 5


def test_responses_stream(oai, script):
    script("openai_stream")
    events = list(oai.responses.create(model="gpt-native", input="Say hello", stream=True))
    types = [e.type for e in events]
    assert types[0] == "response.created" and types[-1] == "response.completed"
    assert "".join(e.delta for e in events if e.type == "response.output_text.delta") == TEXT
    assert events[-1].response.output_text == TEXT
    assert events[-1].response.model == "gpt-native"


def test_responses_function_call(oai, script):
    script("openai_function_call")
    resp = oai.responses.create(model="gpt-native", input="Weather in Tokyo?", tools=[WEATHER_OPENAI])
    call = resp.output[0]
    assert call.type == "function_call" and call.name == "get_weather"
    assert call.arguments == '{"city":"Tokyo"}' and call.call_id == "call_up_1"


def test_responses_retrieve_by_returned_id(oai, script):
    """The id a create returns names the deployment, so a later retrieve reaches it."""
    script("openai_text", "openai_text")
    created = oai.responses.create(model="gpt-native", input="Say hello")
    got = oai.responses.retrieve(created.id)
    assert got.output_text == TEXT


def test_responses_upstream_400(oai, script):
    script("openai_error_400")
    with pytest.raises(openai.BadRequestError) as e:
        oai.responses.create(model="gpt-native", input="hi", temperature=5)
    assert "temperature" in str(e.value)


def test_responses_unknown_model(oai):
    with pytest.raises(openai.BadRequestError) as e:
        oai.responses.create(model="nope", input="hi")
    assert "Invalid model name passed in model=nope" in str(e.value)


def test_models_list(oai):
    # the router-* groups are the router's differential test's
    ids = [m.id for m in oai.models.list() if not m.id.startswith("router-")]
    assert set(ids) == {"gpt-native", "gpt-pair", "gpt-native-timeout", "claude-native", "claude-native-timeout", "claude-sonnet", "claude-bedrock", "claude-bedrock-timeout", "claude-bedrock-invoke", "nova-bedrock", "nova-bedrock-timeout", "gpt-azure", "gpt-azure-v1", "gpt-azure-chat-v1", "gpt-mini-chat", "jev", "jev-v1", "jev-images", "jev-old", "jev-drop", "jev-error", "jev-retry",
                        "smart", "smart-direct", "smart-raw", "smart-pair", "smart-order", "smart-heuristic", "jev-classifier", "tier-simple", "tier-order", "tier-medium", "tier-complex", "tier-reasoning",
                        "key-blank-anthropic", "key-padded-anthropic", "key-env-anthropic", "key-blank-azure", "key-padded-azure", "key-env-azure", "key-blank-openai", "key-padded-openai", "key-env-openai", "key-blank-typesafe", "key-padded-typesafe", "key-env-typesafe", "profile-bedrock", "profile-bedrock-claude", "profile-bedrock-cooled", "profile-bedrock-invoke", "profile-bedrock-invoke-claude", "gpt-azure-marks", "gpt-azure-no-marks"}


def test_wrong_key(target):
    client = openai.OpenAI(base_url=target.url + "/v1", api_key="sk-wrong-key-0123456789", max_retries=0)
    with pytest.raises(openai.AuthenticationError):
        client.models.list()


# --- Anthropic SDK, Messages API ------------------------------------------------------------------


def test_messages_text(ant, script):
    script("anthropic_text")
    msg = ant.messages.create(
        model="claude-native", max_tokens=256, system="Be brief", messages=[{"role": "user", "content": "Say hello"}]
    )
    assert msg.content[0].text == TEXT
    assert msg.model == "claude-native"
    assert msg.stop_reason == "end_turn"


def test_messages_stream(ant, script):
    script("anthropic_stream")
    with ant.messages.stream(
        model="claude-native", max_tokens=256, messages=[{"role": "user", "content": "Say hello"}]
    ) as stream:
        text = "".join(stream.text_stream)
        final = stream.get_final_message()
    assert text == TEXT
    assert final.stop_reason == "end_turn" and final.usage.output_tokens == 5
    assert final.model == "claude-native"


def test_messages_tool_use(ant, script):
    script("anthropic_tool_use")
    msg = ant.messages.create(
        model="claude-native",
        max_tokens=256,
        tools=[WEATHER_ANTHROPIC],
        messages=[{"role": "user", "content": "Weather in Tokyo?"}],
    )
    tool = next(b for b in msg.content if b.type == "tool_use")
    assert tool.name == "get_weather" and tool.input == {"city": "Tokyo"}
    assert msg.stop_reason == "tool_use"


def test_messages_stream_tool_use(ant, script):
    script("anthropic_stream_tool_use")
    with ant.messages.stream(
        model="claude-native",
        max_tokens=256,
        tools=[WEATHER_ANTHROPIC],
        messages=[{"role": "user", "content": "Weather in Tokyo?"}],
    ) as stream:
        final = stream.get_final_message()
    tool = final.content[0]
    assert tool.type == "tool_use" and tool.input == {"city": "Tokyo"}


def test_messages_count_tokens(ant, script):
    script("anthropic_count_tokens")
    got = ant.messages.count_tokens(model="claude-native", messages=[{"role": "user", "content": "Say hello"}])
    assert got.input_tokens == 10


def test_messages_upstream_400(ant, script):
    script("anthropic_error_400")
    with pytest.raises(anthropic.BadRequestError) as e:
        ant.messages.create(model="claude-native", max_tokens=4096, messages=[{"role": "user", "content": "hi"}])
    assert "max_tokens" in str(e.value)


def test_messages_upstream_429(ant, script):
    # LiteLLM retries a rate limit twice before giving up
    script("anthropic_error_429", "anthropic_error_429", "anthropic_error_429")
    with pytest.raises(anthropic.RateLimitError):
        ant.messages.create(model="claude-native", max_tokens=5, messages=[{"role": "user", "content": "hi"}])


def test_messages_wrong_key(target):
    client = anthropic.Anthropic(base_url=target.url, api_key="sk-wrong-key-0123456789", max_retries=0)
    with pytest.raises(anthropic.AuthenticationError):
        client.messages.create(model="claude-native", max_tokens=5, messages=[{"role": "user", "content": "hi"}])


# --- Anthropic SDK, Messages API on Bedrock (InvokeModel) ------------------------------------------


def test_bedrock_text(ant, script):
    script("anthropic_text")
    msg = ant.messages.create(
        model="claude-bedrock", max_tokens=256, system="Be brief", messages=[{"role": "user", "content": "Say hello"}]
    )
    assert msg.content[0].text == TEXT
    assert msg.stop_reason == "end_turn" and msg.usage.output_tokens == 5


def test_bedrock_stream(ant, script):
    script("bedrock_stream")
    with ant.messages.stream(
        model="claude-bedrock", max_tokens=256, messages=[{"role": "user", "content": "Say hello"}]
    ) as stream:
        text = "".join(stream.text_stream)
        final = stream.get_final_message()
    assert text == TEXT
    assert final.stop_reason == "end_turn" and final.usage.output_tokens == 5


def test_bedrock_stream_tool_use(ant, script):
    script("bedrock_stream_tool_use")
    with ant.messages.stream(
        model="claude-bedrock",
        max_tokens=256,
        tools=[WEATHER_ANTHROPIC],
        messages=[{"role": "user", "content": "Weather in Tokyo?"}],
    ) as stream:
        final = stream.get_final_message()
    tool = final.content[0]
    assert tool.type == "tool_use" and tool.input == {"city": "Tokyo"}


def test_bedrock_upstream_400(ant, script):
    script("bedrock_error_400")
    with pytest.raises(anthropic.BadRequestError) as e:
        ant.messages.create(model="claude-bedrock", max_tokens=256, messages=[{"role": "user", "content": "hi"}])
    assert "extraneous key [speed]" in str(e.value)


def test_bedrock_upstream_429(ant, script):
    # LiteLLM retries a rate limit twice before giving up
    script("bedrock_error_429", "bedrock_error_429", "bedrock_error_429")
    with pytest.raises(anthropic.RateLimitError):
        ant.messages.create(model="claude-bedrock", max_tokens=5, messages=[{"role": "user", "content": "hi"}])


# --- Translated: Anthropic SDK on an OpenAI deployment, OpenAI SDK on an Anthropic one -----------


def test_messages_on_openai_deployment(ant, script):
    script("openai_text")
    msg = ant.messages.create(model="gpt-native", max_tokens=256, messages=[{"role": "user", "content": "Say hello"}])
    assert msg.content[0].text == TEXT
    assert msg.stop_reason == "end_turn"


def test_messages_stream_on_openai_deployment(ant, script):
    script("openai_stream")
    with ant.messages.stream(
        model="gpt-native", max_tokens=256, messages=[{"role": "user", "content": "Say hello"}]
    ) as stream:
        text = "".join(stream.text_stream)
        final = stream.get_final_message()
    assert text == TEXT and final.stop_reason == "end_turn"


def test_messages_stream_tool_on_openai_deployment(ant, script):
    script("openai_stream_function")
    with ant.messages.stream(
        model="gpt-native",
        max_tokens=256,
        tools=[WEATHER_ANTHROPIC],
        messages=[{"role": "user", "content": "Weather in Tokyo?"}],
    ) as stream:
        final = stream.get_final_message()
    tool = next(b for b in final.content if b.type == "tool_use")
    assert tool.name == "get_weather" and tool.input == {"city": "Tokyo"}
    assert final.stop_reason == "tool_use"


def test_responses_on_anthropic_deployment(oai, script):
    script("anthropic_text")
    resp = oai.responses.create(model="claude-native", input="Say hello")
    assert resp.output_text == TEXT


def test_responses_stream_on_anthropic_deployment(oai, script):
    script("anthropic_stream")
    events = list(oai.responses.create(model="claude-native", input="Say hello", stream=True))
    assert "".join(e.delta for e in events if e.type == "response.output_text.delta") == TEXT
    assert events[-1].type == "response.completed"
    assert events[-1].response.output_text == TEXT


def test_responses_function_call_on_anthropic_deployment(oai, script):
    script("anthropic_tool_use")
    resp = oai.responses.create(model="claude-native", input="Weather in Tokyo?", tools=[WEATHER_OPENAI])
    call = next(o for o in resp.output if o.type == "function_call")
    assert call.name == "get_weather" and call.arguments == '{"city": "Tokyo"}'


def test_responses_stream_function_call_on_anthropic_deployment(oai, script):
    script("anthropic_stream_tool_use")
    events = list(oai.responses.create(model="claude-native", input="Weather in Tokyo?", tools=[WEATHER_OPENAI], stream=True))
    done = [e for e in events if e.type == "response.function_call_arguments.done"]
    assert done and done[0].arguments == '{"city": "Tokyo"}'
