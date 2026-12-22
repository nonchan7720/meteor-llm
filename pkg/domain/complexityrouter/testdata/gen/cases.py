"""The cases gen.py runs through LiteLLM's ComplexityRouter.

A route case is a dict:
    name           the case's name
    config         complexity_router_config
    default_model  the deployment's complexity_router_default_model (optional)
    requests       the requests the hook sees in order, each {"kwargs": request kwargs, "reply": the fake Jev's reply}

The model groups are GROUPS (each an openai deployment whose model_info is the value) and, in gen.py, jev
(typesafe/jev-latest), jev-long (with the long-context header), jev-small (max_input_tokens 400) and mini
(openai/gpt-4o-mini, whose output ceiling comes from the cost map).
"""

GROUPS = {
    "small": {},
    "med": {"max_output_tokens": 8192},
    "big": {"max_output_tokens": 4096},
    "big2": {"max_output_tokens": 2048},
    "deep": {},
    "nr": {},
}

TIERS = {"SIMPLE": "small", "MEDIUM": "med", "COMPLEX": "big", "REASONING": "deep"}
JEV = {"classifier_type": "jev", "opensource_classifier_config": {"api_key": "k"}, "context_compaction": False}


def answer(choice, probabilities=None, confidence=0.6, model="jev-1.14.0", usage=None, **extra):
    a = {"type": "choice", "choice": choice,
         "probabilities": probabilities if probabilities is not None else {choice: 0.7, "SIMPLE": 0.3}}
    if confidence is not None:
        a["confidence"] = confidence
    out = {"model": model, "answers": {"tier": a}, **extra}
    if usage is not False:
        out["usage"] = usage or {"input_tokens": 1000, "output_tokens": 3}
    return out


ANSWER_COMPLEX = answer("COMPLEX")


def chat(*messages, **kw):
    return {"model": "smart", "messages": list(messages), **kw}


def user(text):
    return {"role": "user", "content": text}


def cfg(**kw):
    return {**JEV, "tiers": TIERS, **kw}


CASES = []


def case(name, config, *requests, default_model=None):
    CASES.append({"name": name, "config": config, "default_model": default_model,
                  "requests": [r if "kwargs" in r else {"kwargs": r} for r in requests]})


def req(kwargs, reply=ANSWER_COMPLEX):
    return {"kwargs": kwargs, "reply": reply}


# --- the classifier's state ---------------------------------------------------------------------
case("single_turn", cfg(), chat(user("design a retry system")))
case("system_prompt", cfg(), chat({"role": "system", "content": "You are helpful."}, user("design a retry system")))
case("system_prompt_not_stripped", cfg(), chat({"role": "system", "content": "  Be terse. <system-reminder>x</system-reminder> "},
                                               user("hi")))
case("system_prompt_list", cfg(), chat({"role": "system", "content": [{"type": "text", "text": " A "}, {"type": "text", "text": "B"}]},
                                       user("hi")))
case("last_system_wins", cfg(), chat({"role": "system", "content": "first"}, user("a"), {"role": "assistant", "content": "b"},
                                     {"role": "system", "content": ""}, {"role": "system", "content": "second"}, user("c")))
case("developer_not_system", cfg(), chat({"role": "developer", "content": "dev"}, user("hi")))
case("multi_turn", cfg(tier_labels={"SIMPLE": "Cheap", "MEDIUM": "Standard", "COMPLEX": "Premium", "REASONING": "Deep"}),
     req(chat({"role": "system", "content": "You are helpful."},
              user("first question about retries"),
              {"role": "assistant", "content": "answer one"},
              {"role": "user", "content": [{"type": "text", "text": "<system-reminder>noise</system-reminder> second"},
                                           {"type": "image_url", "image_url": {"url": "https://x/y.png"}}]},
              {"role": "assistant", "content": None, "tool_calls": [{"id": "c1", "type": "function",
                                                                     "function": {"name": "f", "arguments": "{}"}}]},
              {"role": "tool", "tool_call_id": "c1", "content": "tool output text"},
              user("now rewrite the retry path")),
         answer("Premium", {"Cheap": 0.1, "Standard": 0.2, "Premium": 0.6, "Deep": 0.1})))
case("history_window", cfg(), chat(user("one"), user("two"), user("three"), user("four"), user("five"), user("six")))
case("history_repeats_dropped", cfg(), chat(user("continue"), user("real work"), user("continue"), user("continue")))
case("history_window_zero", cfg(classifier_context_window_size=0), chat(user("one"), user("two")))
case("history_assistant_turns", cfg(classifier_context_include_assistant_turns=True),
     chat(user("one"), {"role": "assistant", "content": "reply one"}, user("two")))
case("history_budget", cfg(classifier_context_budget_chars=300),
     chat(user("a" * 200), user("b" * 150), user("c" * 50), user("now")))
case("history_budget_small_cut", cfg(classifier_context_budget_chars=300),
     chat(user("a" * 100), user("b" * 190), user("now")))
case("history_per_turn", cfg(classifier_context_per_turn_chars=130),
     chat(user("x" * 300), user("short"), user("now")))
case("history_one_turn_no_size", cfg(), chat({"role": "assistant", "content": "hello there"}, user("now")))
case("tokens_count_all_roles", cfg(),
     chat({"role": "system", "content": "s" * 41}, user("u" * 9), {"role": "assistant", "content": "a" * 7},
          {"role": "tool", "content": [{"type": "text", "text": "t" * 13}]},
          {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "x", "content": [{"type": "text", "text": "r" * 17}]},
                                       {"type": "image", "source": {"type": "base64", "data": "QUFB"}}]},
          user("final ask")))
case("reminder_only_turn_skipped", cfg(),
     chat(user("the real ask"), {"role": "user", "content": "<system-reminder>only noise</system-reminder>"}))
case("reminder_unclosed", cfg(), chat(user("before <system-reminder> after")))
case("reminder_case_insensitive", cfg(), chat(user("A <SYSTEM-REMINDER>x</System-Reminder> B <system-reminder>y</system-reminder> C")))
case("reminder_nested_gap", cfg(), chat(user("<system-reminder>a</system-reminder><system-reminder>b</system-reminder>  ask  ")))
case("codex_markers", cfg(),
     chat(user("<environment_context>cwd</environment_context> fix the bug <user_instructions>u</user_instructions>"),
          metadata={"user_agent": "codex_cli_rs/0.1"}))
case("opencode_markers", cfg(), chat(user("<task_result>r</task_result> go"), metadata={"user_agent": "OpenCode/1.2"}))
case("claude_code_drops_system", cfg(),
     chat({"role": "system", "content": "huge env"}, user("fix it"), metadata={"user_agent": "claude-cli/2.0.1 (external)"}))
case("claude_code_litellm_metadata", cfg(),
     chat({"role": "system", "content": "huge env"}, user("fix it"), litellm_metadata={"user_agent": "claude-code/2.0"}))
case("custom_reminder_markers", cfg(reminder_markers=[{"open": "[[", "close": "]]"}]),
     chat(user("keep <system-reminder>x</system-reminder> [[drop]] this")))
case("instructions_override", cfg(opensource_classifier_config={"api_key": "k", "instructions": " Choose wisely. ",
                                                                "model": "jev-1.13.0", "timeout_ms": 1500}),
     chat(user("hi")))
case("non_ascii_html", cfg(), chat(user("hello é <b>&  料理")))

# --- surfaces ----------------------------------------------------------------------------------------
case("responses_string", cfg(), {"model": "smart", "input": "write a parser", "instructions": "Be terse.",
                                 "litellm_metadata": {"user_api_key_request_route": "/v1/responses"}})
case("responses_items", cfg(), {"model": "smart", "litellm_metadata": {"user_api_key_request_route": "/v1/responses"},
                                "input": [
                                    {"type": "message", "role": "developer", "content": "dev rules"},
                                    {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "first"}]},
                                    {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "ok"}]},
                                    {"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{}"},
                                    {"type": "function_call_output", "call_id": "c1", "output": "out"},
                                    {"role": "user", "content": "second"},
                                ]})
case("responses_system_item", cfg(), {"model": "smart", "litellm_metadata": {"user_api_key_request_route": "/v1/responses"},
                                      "input": [{"role": "system", "content": "sys item"}, {"role": "user", "content": "go"}]})
case("messages_surface", cfg(), chat({"role": "user", "content": [{"type": "text", "text": "<system-reminder>x</system-reminder> explain monads"}]},
                                     system="SYS", max_tokens=50))
case("messages_tool_result", cfg(), chat(user("refactor this module"),
                                         {"role": "assistant", "content": [{"type": "tool_use", "id": "t", "name": "read", "input": {}}]},
                                         {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "t", "content": "file body"}]}))
case("encrypted_agent_task", cfg(), {"model": "smart", "input": [
    {"type": "agent_message", "content": [{"type": "input_text", "text": "do it"},
                                          {"type": "encrypted_content", "encrypted_content": "abc"}]}]})

# --- no ask ------------------------------------------------------------------------------------------
case("no_messages", cfg(), {"model": "smart", "messages": []})
case("no_user_turn", cfg(), chat({"role": "system", "content": "s"}, {"role": "assistant", "content": "a"}))
case("only_reminders", cfg(), chat(user("<system-reminder>x</system-reminder>")))

# --- the answer --------------------------------------------------------------------------------------
case("answer_lowercase", cfg(), req(chat(user("x")), answer(" medium ")))
case("answer_label_or_name", cfg(tier_labels={"COMPLEX": "Premium"}),
     req(chat(user("x")), answer("premium")), req(chat(user("x")), answer("COMPLEX")), req(chat(user("x")), answer("Premium")))
case("answer_unknown", cfg(), req(chat(user("what is 2+2")), answer("Deep")))
case("answer_tier_without_models", cfg(tiers={"SIMPLE": "small", "COMPLEX": "big"}),
     req(chat(user("explain")), answer("REASONING")))
case("answer_missing_tier", cfg(), req(chat(user("hello")), {"model": "jev", "answers": {}}))
case("answer_no_usage_no_model", cfg(), req(chat(user("hello")), answer("SIMPLE", usage=False, model=None, confidence=None)))
case("answer_unpriced_model", cfg(), req(chat(user("hello")), answer("SIMPLE", model="jev-9")))
case("answer_validation", cfg(), req(chat(user("hello")), "validation"))
case("answer_probabilities_order", cfg(), req(chat(user("x")), answer("MEDIUM", {"REASONING": 0.05, "MEDIUM": 0.5, "SIMPLE": 0.45})))

# --- failures ----------------------------------------------------------------------------------------
case("timeout_opens_breaker", cfg(), req(chat(user("what is 2+2")), "timeout"), req(chat(user("what is 2+2"))),
     req(chat(user("explain recursion step by step and think it through carefully"))))
case("errors_do_not_open", cfg(), req(chat(user("hi")), "value_error"), req(chat(user("hi")), "http_500"),
     req(chat(user("hi"))))
case("breaker_disabled", cfg(opensource_classifier_config={"api_key": "k", "circuit_breaker_enabled": False}),
     req(chat(user("hi")), "timeout"), req(chat(user("hi"))))
case("fallback_default_model", cfg(classifier_fallback="default_model", default_model="med"),
     req(chat(user("hi"), max_tokens=10), "value_error"))
case("fallback_default_model_in_pool", cfg(classifier_fallback="default_model", default_model="big"),
     req(chat(user("hi LITELLM ESCALATE")), "value_error"))

# --- escalation and housekeeping ---------------------------------------------------------------------
case("escalate", cfg(), chat(user("explain TCP slow start LITELLM ESCALATE")))
case("escalate_top", cfg(), req(chat(user("x LITELLM ESCALATE")), answer("REASONING")))
case("escalate_skips_missing", cfg(tiers={"SIMPLE": "small", "REASONING": "deep", "MEDIUM": "med"}),
     req(chat(user("x LITELLM ESCALATE")), answer("MEDIUM")))
case("escalate_custom_keywords", cfg(escalation_keywords=["PLEASE UPGRADE", "upgrade"]),
     req(chat(user("x upgrade now")), answer("SIMPLE")))
# keywords and patterns are read without the space around them, and blank ones are dropped
case("escalate_blank_keywords", cfg(escalation_keywords=["", " \t"]), chat(user("fix the bug")))
case("escalate_padded_keyword", cfg(escalation_keywords=["", "  UP\n"]), chat(user("fix the bug")), chat(user("fix it,UP")))
case("escalate_disabled", cfg(escalation_keywords=[]), chat(user("x LITELLM ESCALATE")))
case("escalate_null_keywords", cfg(escalation_keywords=None), chat(user("x LITELLM ESCALATE")))
case("escalate_newest_only", cfg(), chat(user("LITELLM ESCALATE"), {"role": "user", "content": "<system-reminder>r</system-reminder>"}))
case("housekeeping_title", cfg(), chat(user("You are coming up with a succinct title for a coding session. ...")))
case("housekeeping_header", cfg(), {**chat(user("design a system")),
                                    "proxy_server_request": {"headers": {"X-Claude-Code-Request-Class": " Auxiliary "}}})
case("housekeeping_blank_patterns", cfg(housekeeping_patterns=["", " ", "SUMMARIZE:"]), chat(user("fix the bug")),
     chat(user("SUMMARIZE: the log")))
case("housekeeping_padded_pattern", cfg(housekeeping_patterns=[" SUMMARIZE: "]), chat(user("SUMMARIZE:the log")))
case("housekeeping_custom", cfg(housekeeping_patterns=["SUMMARIZE:"]), chat(user("SUMMARIZE: the log")))
case("housekeeping_off", cfg(route_housekeeping_to_cheapest_tier=False),
     chat(user("Describe your most recent action in 3-5 words using present tense")))
case("housekeeping_cheapest_with_models", cfg(tiers={"MEDIUM": "med", "COMPLEX": "big"}),
     chat(user("Write the title in the predominant language of the session")))

# --- tiers and params --------------------------------------------------------------------------------
case("non_reasoning_tier", cfg(enable_non_reasoning_tier=True, tiers={**TIERS, "NON_REASONING": "nr"}),
     req(chat(user("reformat this")), answer("NON_REASONING")))
case("object_tier_params", cfg(tiers={"SIMPLE": "small", "MEDIUM": "med",
                                      "COMPLEX": {"model_name": "big", "litellm_params": {"temperature": 0.2, "reasoning_effort": "high"}},
                                      "REASONING": [{"model_name": "deep", "litellm_params": {"max_tokens": 777}}]}),
     req(chat(user("x"), max_tokens=10)), req(chat(user("x")), answer("REASONING")))
case("max_tokens_clamp", cfg(max_tokens_from_tier_model="clamp"),
     req(chat(user("x"), max_tokens=100)), req(chat(user("x"), max_completion_tokens=9000, max_tokens="50")),
     req(chat(user("x")), answer("MEDIUM")), req(chat(user("x"), max_tokens=True)))
case("max_tokens_off", cfg(max_tokens_from_tier_model=False), chat(user("x"), max_tokens=100))
case("max_tokens_cost_map", cfg(tiers={**TIERS, "COMPLEX": "mini"}), chat(user("x")))
case("pool_single_list", cfg(tiers={**TIERS, "COMPLEX": ["big"]}), chat(user("x")))
case("default_model_param", cfg(), chat(user("x")), default_model="small")
case("custom_tiers", {**JEV, "tier_definitions": [{"name": "fast", "description": "quick answers"},
                                                  {"name": "Simple"},
                                                  {"name": "thorough", "description": "hard work"}],
                      "fallback_tier": "thorough", "tiers": {"fast": "small", "Simple": "med", "thorough": "big"}},
     req(chat(user("x")), answer("FAST")), req(chat(user("x")), answer("simple")),
     req(chat(user("x LITELLM ESCALATE")), "timeout"), req(chat(user("y"))))
case("heuristic_classifier", {"tiers": TIERS, "context_compaction": False},
     chat(user("what is 2+2")), chat(user("Prove step by step that the algorithm is correct; think through each case.")))
case("deployment_name", {**cfg(), "opensource_classifier_config": {"deployment_name": "jev"}},
     req(chat(user("hi")), answer("SIMPLE", classifier_cost=0.5, classifier_provider="typesafe")))
case("deployment_name_unknown_limits", {**cfg(), "opensource_classifier_config": {"deployment_name": "nope"}},
     req(chat(user("hi")), answer("SIMPLE", classifier_cost=None, classifier_provider="localjev")))
case("deployment_long_context", {**cfg(), "opensource_classifier_config": {"deployment_name": "jev-long"}}, chat(user("hi")))
case("deployment_small_budget", {**cfg(), "opensource_classifier_config": {"deployment_name": "jev-small"}},
     chat(user("word " * 400)))

# --- budget ------------------------------------------------------------------------------------------
case("budget_truncates", cfg(), chat({"role": "system", "content": "system rule. " * 3000}, user("alpha beta gamma " * 9000)))
case("budget_untrimmable", {**cfg(), "opensource_classifier_config": {"deployment_name": "jev-small"},
                            "classifier_context_budget_chars": 8000},
     chat(user("p" * 100), user("q" * 5000), user("ask")))

# --- configs -------------------------------------------------------------------------------------------
CONFIGS = []


def config(name, c, default_model=None):
    CONFIGS.append({"name": name, "config": c, "default_model": default_model})


config("ok", cfg())
config("jev_alias_config", {"classifier_type": "jev", "jev_classifier_config": {"api_key": "k"}, "tiers": TIERS})
config("both_aliases", {"classifier_type": "jev", "jev_classifier_config": {"api_key": "k"},
                        "opensource_classifier_config": {"api_key": "k"}, "tiers": TIERS})
config("missing_oss_config", {"classifier_type": "jev", "tiers": TIERS})
config("oss_config_without_type", {"opensource_classifier_config": {"api_key": "k"}, "tiers": TIERS})
config("api_base_without_key", cfg(opensource_classifier_config={"api_base": "https://x"}))
config("blank_key", cfg(opensource_classifier_config={"api_key": "  "}))
config("blank_instructions", cfg(opensource_classifier_config={"api_key": "k", "instructions": " "}))
config("deployment_and_key", cfg(opensource_classifier_config={"deployment_name": "jev", "api_key": "k"}))
config("unknown_oss_field", cfg(opensource_classifier_config={"api_key": "k", "foo": 1}))
config("timeout_zero", cfg(opensource_classifier_config={"api_key": "k", "timeout_ms": 0}))
config("cooldown_zero", cfg(opensource_classifier_config={"api_key": "k", "circuit_breaker_cooldown_seconds": 0}))
config("provider_typesafe", cfg(opensource_classifier_config={"api_key": "k", "provider": "typesafe"}))
config("provider_laya", cfg(opensource_classifier_config={"provider": "laya", "api_base": "https://laya.example"}))
config("env_key", cfg(opensource_classifier_config={}))
config("unknown_top_level", cfg(foo=1))
config("tiers_object_list", cfg(tiers={"SIMPLE": ["small", {"model_name": "med", "litellm_params": {"temperature": 0}}],
                                       "MEDIUM": {"model_name": "med"}, "COMPLEX": "big", "REASONING": []}))
config("tiers_duplicate", cfg(tiers={"SIMPLE": ["small", "small"], "MEDIUM": "med", "COMPLEX": "big", "REASONING": "deep"}))
config("tiers_unknown_tier", cfg(tiers={"SIMPLE": "small", "HUGE": "big"}))
config("tiers_lowercase_key", cfg(tiers={"simple": "small", "MEDIUM": "med"}))
config("non_reasoning_without_flag", cfg(tiers={**TIERS, "NON_REASONING": "nr"}))
config("non_reasoning_flag_without_tier", cfg(enable_non_reasoning_tier=True))
config("labels_duplicate", cfg(tier_labels={"SIMPLE": "A", "MEDIUM": "a"}))
config("labels_other_canonical", cfg(tier_labels={"SIMPLE": "medium"}))
config("labels_blank", cfg(tier_labels={"SIMPLE": " "}))
config("labels_own_canonical", cfg(tier_labels={"SIMPLE": "simple"}))
config("fallback_tier_without_definitions", cfg(fallback_tier="SIMPLE"))
config("definitions_without_fallback", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}, {"name": "b", "description": "y"}],
                                        "tiers": {"a": "small", "b": "big"}})
config("definitions_one", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}], "fallback_tier": "a",
                           "tiers": {"a": "small"}})
config("definitions_no_description", {**JEV, "tier_definitions": [{"name": "a"}, {"name": "b", "description": "y"}],
                                      "fallback_tier": "b", "tiers": {"a": "small", "b": "big"}})
config("definitions_tiers_mismatch", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}, {"name": "b", "description": "y"}],
                                      "fallback_tier": "b", "tiers": {"a": "small"}})
config("definitions_with_labels", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}, {"name": "b", "description": "y"}],
                                   "fallback_tier": "b", "tiers": {"a": "small", "b": "big"}, "tier_labels": {"SIMPLE": "Q"}})
config("definitions_with_default_model_fallback", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}, {"name": "b", "description": "y"}],
                                                   "fallback_tier": "b", "tiers": {"a": "small", "b": "big"},
                                                   "classifier_fallback": "default_model"})
config("default_model_fallback_needs_model", cfg(classifier_fallback="default_model", tiers={"COMPLEX": "big"}))
config("default_model_resolved", cfg(tiers={"SIMPLE": "small", "COMPLEX": "big"}))
config("default_model_from_medium_list", cfg(tiers={"MEDIUM": ["med", "big"], "SIMPLE": "small"}))
config("classification_prompt_rejected", cfg(classification_prompt="x"))
config("classifier_plugin_rejected", cfg(classifier_plugin={"name": "x"}))
config("window_negative", cfg(classifier_context_window_size=-1))
config("budget_zero", cfg(classifier_context_budget_chars=0))
config("per_turn_zero", cfg(classifier_context_per_turn_chars=0))
config("max_tokens_bad", cfg(max_tokens_from_tier_model="yes"))
config("classifier_fallback_bad", cfg(classifier_fallback="none"))
config("classifier_type_bad", cfg(classifier_type="magic"))
config("misplaced_setting", cfg(tiers={**TIERS, "COMPLEX": {"model_name": "big", "litellm_params": {"tier_labels": {}}}}))
config("blank_deployment_name", {**JEV, "opensource_classifier_config": {"provider": "jev", "deployment_name": " "}, "tiers": {"SIMPLE": "small"}})
config("blank_escalation_with_definitions", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}, {"name": "b", "description": "y"}],
                                             "fallback_tier": "b", "tiers": {"a": "small", "b": "big"}, "escalation_keywords": [" "]})
config("escalation_with_definitions", {**JEV, "tier_definitions": [{"name": "a", "description": "x"}, {"name": "b", "description": "y"}],
                                       "fallback_tier": "b", "tiers": {"a": "small", "b": "big"}, "escalation_keywords": ["UP"]})

# --- more Responses input shapes (appended) -------------------------------------------------------------
R = {"user_api_key_request_route": "/v1/responses"}
case("responses_assistant_text", cfg(classifier_context_include_assistant_turns=True),
     {"model": "smart", "litellm_metadata": R, "input": [
         {"role": "user", "content": "q1"},
         {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "a1"}, {"type": "refusal", "refusal": "no"}]},
         {"type": "reasoning", "id": "r", "summary": [{"type": "summary_text", "text": "thinking"}]},
         {"role": "user", "content": [{"type": "input_text", "text": "q2"}, {"type": "input_image", "image_url": "data:image/png;base64,QUFB"}]},
         {"role": "assistant", "content": "plain assistant"},
         {"role": "user", "content": [{"type": "input_text", "text": " q3 "}, {"type": "input_text", "text": "tail"}]}]})
case("responses_agent_message_plain", cfg(), {"model": "smart", "litellm_metadata": R, "input": [
    {"type": "agent_message", "content": [{"type": "input_text", "text": "do it"}]}]})
case("responses_no_route", cfg(), {"model": "smart", "input": "hello there", "instructions": "Rules."})
case("responses_empty_instructions", cfg(), {"model": "smart", "litellm_metadata": R, "input": "x", "instructions": ""})
case("responses_input_list_strings", cfg(), {"model": "smart", "litellm_metadata": R, "input": [
    {"role": "user", "content": "first"}, {"type": "function_call_output", "call_id": "c", "output": "o"}]})
case("chat_name_and_refusal", cfg(), chat({"role": "user", "name": "bob", "content": [{"type": "text", "text": "hey"}, {"type": "text"}]},
                                          {"role": "assistant", "content": [{"type": "refusal", "refusal": "r"}]}, user("again")))
