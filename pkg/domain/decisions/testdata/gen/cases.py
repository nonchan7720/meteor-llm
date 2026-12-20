"""The cases gen.py sends to LiteLLM's proxy.

A case is a dict:
    name     the case's name
    model    the model group of gen.py's config (default "jev")
    body     the request body: a dict, written with json.dumps(ensure_ascii=False), or a str sent as it is
    headers  extra client request headers
    reply    what the fake TypeSafe answers: a dict (written with json.dumps), a str sent as it is, or None for
             an answer to every question it was sent (default_reply in gen.py)
"""

S = "Customer wrote: I was charged twice for order #4411 and want one charge refunded today."

Q = {
    "is_refund_request": {"type": "noul", "instructions": "Is the customer asking for a refund?"},
    "urgency": {"type": "choice", "instructions": "How urgent is this?",
                "criteria": {"low": "can wait a week", "high": "needs action today"}},
    "frustration": {"type": "score", "instructions": "How frustrated is the customer?",
                    "criteria": ["calm", "mildly annoyed", "angry"]},
}

NOUL = {"type": "noul", "instructions": "x"}
BOX = {"type": "box", "instructions": "the coffee mug in `photo`"}
PNG = "iVBORw0KGgo="
ASSET = {"type": "image", "format": "png", "data_base64": PNG}


def _q(question):
    return {"model": "jev", "state": S, "questions": {"q": question}}


def _with(**fields):
    return {"model": "jev", "state": S, "questions": Q, **fields}


CASES = []


def case(name, body, model=None, headers=None, reply=None):
    if isinstance(body, dict) and model is not None:
        body = {**body, "model": model}
    CASES.append({"name": name, "body": body, "headers": headers or {}, "reply": reply})


# --- the request: state ------------------------------------------------------------------------
case("ok", _with())
case("state_object", {"model": "jev", "state": {"ticket": S, "n": 1, "f": 1.5, "ok": True, "none": None},
                      "questions": Q})
case("state_array", {"model": "jev", "state": [S, {"a": [1, 2.0, "x"]}], "questions": Q})
case("state_empty_string", {"model": "jev", "state": "", "questions": Q})
case("state_empty_object", {"model": "jev", "state": {}, "questions": Q})
case("state_empty_array", {"model": "jev", "state": [], "questions": Q})
case("state_null", {"model": "jev", "state": None, "questions": Q})
case("state_number", {"model": "jev", "state": 5, "questions": Q})
case("state_float", {"model": "jev", "state": 1.5, "questions": Q})
case("state_bool", {"model": "jev", "state": True, "questions": Q})
case("state_missing", {"model": "jev", "questions": Q})
case("state_unicode", {"model": "jev", "state": "料理の注文 \u00e9\u00e8 \U0001F600 \u2028 tab\t nl\n \u007f \"q\" \\",
                       "questions": {"料理": {"type": "noul", "instructions": "注文ですか？"}}})
case("state_numbers", {"model": "jev", "state": {"i": 10, "big": 12345678901234567890, "neg": -0, "f": 1e-7,
                                                 "e": 1e16, "g": 0.1, "h": 100.0, "k": 1e22, "m": -2.5e-5},
                       "questions": Q})
case("state_number_text", '{"model":"jev","state":{"a":1.0,"b":1E5,"c":-0.0,"d":1e-5,"e":0.00001,"f":123456789012345678},'
                          '"questions":{"q":{"type":"noul","instructions":"x"}}}')
case("state_escapes", '{"model":"jev","state":"\\u00e9\\ud83d\\ude00\\u0000\\/","questions":{"q":{"type":"noul","instructions":"x"}}}')

case("state_number_overflow", '{"model":"jev","state":{"a":1e400},"questions":{"q":{"type":"noul","instructions":"x"}}}')
case("body_array", '[]')
case("body_string", '"x"')
case("body_not_json", '{x')
case("client_model_info", {"model": "jev", "state": "photo", "questions": {"b": BOX},
                           "model_info": {"supports_box_questions": True}, "use_litellm_proxy": True},
     model="jev-113-images")

# --- the request: questions --------------------------------------------------------------------
case("questions_missing", {"model": "jev", "state": S})
case("questions_null", {"model": "jev", "state": S, "questions": None})
case("questions_empty", {"model": "jev", "state": S, "questions": {}})
case("questions_list", {"model": "jev", "state": S, "questions": [Q["urgency"]]})
case("questions_string", {"model": "jev", "state": S, "questions": "q"})
case("questions_129", {"model": "jev", "state": S,
                       "questions": {f"q{i}": {"type": "noul", "instructions": f"is it {i}?"} for i in range(129)}})
case("question_name_empty", {"model": "jev", "state": S, "questions": {"": NOUL}})
case("question_name_space", {"model": "jev", "state": S, "questions": {" ": NOUL}})
case("question_names_order", {"model": "jev", "state": S,
                              "questions": {"z": NOUL, "a": NOUL, "m": {"type": "noul", "criteria": {"true": "t"}}}})
case("question_name_duplicate", '{"model":"jev","state":"s","questions":{"a":{"type":"noul","instructions":"first"},'
                                '"b":{"type":"noul","instructions":"b"},"a":{"type":"noul","instructions":"second"}}}')
case("question_not_object", _q("noul"))
case("question_null", _q(None))
case("question_list", _q([NOUL]))
case("question_type_missing", _q({"instructions": "x"}))
case("question_type_null", _q({"type": None, "instructions": "x"}))
case("question_type_number", _q({"type": 1, "instructions": "x"}))
case("question_type_unknown", _q({"type": "predicate", "instructions": "x"}))
case("question_type_upper", _q({"type": "NOUL", "instructions": "x"}))
case("question_extras", _q({"foo": 1, "type": "noul", "bar": {"x": [1, None]}, "instructions": "x", "baz": None}))
case("question_extras_choice", _q({"type": "choice", "criteria": {"a": None, "b": "B"}, "weight": 2.5,
                                   "instructions": "pick"}))
case("question_extras_score", _q({"type": "score", "extra": "e", "criteria": ["lo", "hi"]}))

# noul
case("noul_instructions_only", _q({"type": "noul", "instructions": "x"}))
case("noul_instructions_object", _q({"type": "noul", "instructions": {"ask": "x", "n": 1}}))
case("noul_instructions_array", _q({"type": "noul", "instructions": ["x", 1]}))
case("noul_instructions_empty", _q({"type": "noul", "instructions": ""}))
case("noul_instructions_number", _q({"type": "noul", "instructions": 5}))
case("noul_instructions_bool", _q({"type": "noul", "instructions": False}))
case("noul_neither", _q({"type": "noul"}))
case("noul_both_null", _q({"type": "noul", "instructions": None, "criteria": None}))
case("noul_criteria_only", _q({"type": "noul", "criteria": {"true": "yes", "false": None}}))
case("noul_criteria_empty", _q({"type": "noul", "criteria": {}}))
case("noul_criteria_false_only", _q({"type": "noul", "criteria": {"false": {"why": "no"}}}))
case("noul_criteria_bad_key", _q({"type": "noul", "criteria": {"maybe": "x"}}))
case("noul_criteria_upper_key", _q({"type": "noul", "criteria": {"True": "x"}}))
case("noul_criteria_string", _q({"type": "noul", "criteria": "x"}))
case("noul_criteria_list", _q({"type": "noul", "criteria": ["x"]}))
case("noul_criteria_number_value", _q({"type": "noul", "criteria": {"true": 1}}))
case("noul_criteria_and_instructions", _q({"type": "noul", "criteria": {"false": "no", "true": "yes"},
                                           "instructions": "x"}))

# choice
case("choice_missing_criteria", _q({"type": "choice", "instructions": "x"}))
case("choice_criteria_null", _q({"type": "choice", "criteria": None}))
case("choice_criteria_empty", _q({"type": "choice", "criteria": {}}))
case("choice_criteria_one", _q({"type": "choice", "criteria": {"a": None}}))
case("choice_criteria_255", _q({"type": "choice", "criteria": {f"c{i}": None for i in range(255)}}))
case("choice_criteria_256", _q({"type": "choice", "criteria": {f"c{i}": None for i in range(256)}}))
case("choice_criteria_list", _q({"type": "choice", "criteria": ["a", "b"]}))
case("choice_criteria_values", _q({"type": "choice", "criteria": {"s": "x", "o": {"k": "v"}, "l": ["x"], "n": None,
                                                                  "e": ""}}))
case("choice_criteria_number_value", _q({"type": "choice", "criteria": {"a": 1}}))
case("choice_criteria_bool_value", _q({"type": "choice", "criteria": {"a": True}}))
case("choice_criteria_keys", _q({"type": "choice", "criteria": {"true": "t", "false": "f", "": "empty",
                                                                "日本": "jp", "1": "one"}}))
case("choice_instructions_null", _q({"type": "choice", "instructions": None, "criteria": {"a": None}}))

# score
case("score_missing_criteria", _q({"type": "score", "instructions": "x"}))
case("score_criteria_empty", _q({"type": "score", "criteria": []}))
case("score_criteria_one", _q({"type": "score", "criteria": ["only"]}))
case("score_criteria_10", _q({"type": "score", "criteria": [str(i) for i in range(10)]}))
case("score_criteria_11", _q({"type": "score", "criteria": [str(i) for i in range(11)]}))
case("score_criteria_null_item", _q({"type": "score", "criteria": ["a", None]}))
case("score_criteria_number_item", _q({"type": "score", "criteria": ["a", 2]}))
case("score_criteria_objects", _q({"type": "score", "criteria": [{"label": "lo"}, ["mid"], "hi"]}))
case("score_criteria_string", _q({"type": "score", "criteria": "abc"}))
case("score_criteria_object", _q({"type": "score", "criteria": {"0": "a"}}))
case("score_criteria_null", _q({"type": "score", "criteria": None}))

# box
case("box_no_header", _q(BOX))
case("box_instructions_missing", _q({"type": "box"}))
case("box_instructions_null", _q({"type": "box", "instructions": None}))
case("box_images_header", {"model": "jev", "state": "photo", "questions": {"b": BOX, **Q}, "assets": {"photo": ASSET}},
     model="jev-images")
case("box_client_header", {"model": "jev", "state": "photo", "questions": {"b": BOX}},
     headers={"typesafe-danger-zone-images": "true"})
case("box_client_header_upper", {"model": "jev", "state": "photo", "questions": {"b": BOX}},
     headers={"Typesafe-Danger-Zone-Images": " TRUE "})
case("box_client_header_yes", {"model": "jev", "state": "photo", "questions": {"b": BOX}},
     headers={"typesafe-danger-zone-images": "yes"})
case("box_extra_header", {"model": "jev", "state": "photo", "questions": {"b": BOX},
                          "extra_headers": {"typesafe-danger-zone-images": "true"}})
case("box_model_113", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-113-images")
case("box_model_113_flag", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-113-flag")
case("box_model_custom", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-custom-images")
case("box_model_custom_flag", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-custom-flag")
case("box_model_flag_false", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-flag-false")
case("box_model_preview", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-preview-images")
case("box_drop", {"model": "jev", "state": S, "questions": {"b": BOX, **Q}}, model="jev-drop")
case("box_drop_only", {"model": "jev", "state": S, "questions": {"b": BOX}}, model="jev-drop")
case("box_drop_client", {"model": "jev", "state": S, "questions": {"b": BOX, "n": NOUL}, "drop_params": True})
case("box_drop_reply", {"model": "jev", "state": S, "questions": {"first": NOUL, "b": BOX, "last": NOUL}},
     model="jev-drop", reply={"model": "jev-latest", "answers": {
         "first": {"type": "noul", "noul": 0.1}, "b": {"type": "box", "box": {"top": 0, "bottom": 1, "left": 0,
                                                                            "right": 1}, "confidence": 0.5},
         "last": {"type": "noul", "noul": 0.2}}, "usage": {"input_tokens": 3, "output_tokens": 1}})

# --- the request: fields checked after routing ---------------------------------------------------
case("input_field", _with(input="x"))
case("input_null", _with(input=None))
case("extra_top_level", _with(temperature=0.2, metadata={"a": 1}, user="u1", stream=False, prompt_cache_key="k",
                              prompt_cache_options={"mode": "x"}, n=2))
case("stream_true", _with(stream=True))

# images
case("images_data_url", _with(images=["data:image/png;base64," + PNG]))
case("images_url", _with(images=["https://example.com/a.png"]))
case("images_object", _with(images=[{"content_type": "image/png", "base64": PNG}]))
case("images_invalid", _with(images=["not an image"]))
case("images_object_extra", _with(images=[{"content_type": "image/png", "base64": PNG, "x": 1}]))
case("images_object_missing", _with(images=[{"content_type": "image/png"}]))
case("images_null", _with(images=None))
case("images_empty", _with(images=[]))
case("images_string", _with(images="data:image/png;base64," + PNG))
case("images_object_not_list", _with(images={"content_type": "image/png", "base64": PNG}))
case("images_with_header", _with(images=["data:image/png;base64," + PNG]), model="jev-images")
case("images_drop", _with(images=["data:image/png;base64," + PNG, "bad"]), model="jev-drop")
case("images_drop_invalid", _with(images=["bad", 5]), model="jev-drop")
case("images_bad_and_state_bad", {"model": "jev", "state": S, "questions": Q, "images": ["bad"],
                                  "audio": "bad"})

# assets
case("assets_no_header", _with(state="photo", assets={"photo": ASSET}))
case("assets_header", _with(state="photo", assets={"photo": ASSET}), model="jev-images")
case("assets_client_header", _with(state="photo", assets={"photo": ASSET}),
     headers={"typesafe-danger-zone-images": "true"})
case("assets_many", _with(state="a b c", assets={"b": {"format": "jpg", "data_base64": PNG, "type": None},
                                                 "a": {"data_base64": PNG, "format": "jpeg"},
                                                 "写真": {"type": "image", "format": "png", "data_base64": "AAAA"}}),
     model="jev-images")
case("assets_null", _with(assets=None))
case("assets_empty", _with(assets={}))
case("assets_list", _with(assets=[ASSET]), model="jev-images")
case("assets_bad_format", _with(assets={"p": {"format": "gif", "data_base64": PNG}}), model="jev-images")
case("assets_upper_format", _with(assets={"p": {"format": "PNG", "data_base64": PNG}}), model="jev-images")
case("assets_data_url", _with(assets={"p": {"format": "png", "data_base64": "data:image/png;base64," + PNG}}),
     model="jev-images")
case("assets_extra_key", _with(assets={"p": {**ASSET, "x": 1}}), model="jev-images")
case("assets_type_video", _with(assets={"p": {**ASSET, "type": "video"}}), model="jev-images")
case("assets_missing_data", _with(assets={"p": {"format": "png"}}), model="jev-images")
case("assets_ref_blank", _with(assets={" \t": ASSET}), model="jev-images")
case("assets_ref_empty", _with(assets={"": ASSET}), model="jev-images")
case("assets_ref_1024", _with(assets={"a" * 1021 + "é" + "b": ASSET}), model="jev-images")
case("assets_ref_1025", _with(assets={"a" * 1022 + "é" + "b": ASSET}), model="jev-images")
case("assets_drop", _with(assets={"good": ASSET, "bad": {"format": "gif", "data_base64": PNG}}), model="jev-drop")
case("assets_drop_header", _with(assets={"good": ASSET, "bad": {"format": "gif", "data_base64": PNG}, "worse": 5}),
     model="jev-drop-images")
case("assets_drop_header_all_bad", _with(assets={"bad": {"format": "gif", "data_base64": PNG}}),
     model="jev-drop-images")
case("assets_drop_list", _with(assets=[ASSET]), model="jev-drop-images")

# audio and videos
AUDIO = "data:audio/wav;base64,UklGRg=="
VIDEO = "data:video/mp4;base64,AAAA"
case("audio", _with(audio=[AUDIO]))
case("audio_object", _with(audio=[{"content_type": "audio/wav", "base64": "UklGRg=="}]))
case("audio_invalid", _with(audio=["nope"]))
case("audio_five", _with(audio=[AUDIO] * 5))
case("audio_null", _with(audio=None))
case("audio_empty", _with(audio=[]))
case("audio_drop", _with(audio=[AUDIO]), model="jev-drop")
case("audio_drop_invalid", _with(audio="nope"), model="jev-drop")
case("audio_flag", _with(audio=[{"base64": "UklGRg==", "content_type": "audio/wav"}, AUDIO]), model="jev-media")
case("audio_flag_invalid", _with(audio=["nope"]), model="jev-media")
case("videos", _with(videos=[VIDEO]))
case("videos_three", _with(videos=[VIDEO] * 3))
case("videos_flag", _with(videos=[VIDEO, {"content_type": "video/mp4", "base64": "AAAA"}], audio=[AUDIO]),
     model="jev-media")
case("videos_flag_three", _with(videos=[VIDEO] * 3), model="jev-media")
case("videos_drop", _with(videos=[VIDEO, "bad"]), model="jev-drop")
case("media_flag_wrong_mode", _with(audio=[AUDIO]), model="jev-media-chat")

# safety_identifier
case("safety_identifier", _with(safety_identifier="user-1"))
case("safety_identifier_null", _with(safety_identifier=None))
case("safety_identifier_number", _with(safety_identifier=5))
case("safety_identifier_drop", _with(safety_identifier="user-1"), model="jev-drop")
case("safety_identifier_drop_number", _with(safety_identifier=5), model="jev-drop")

# several unsupported parameters
case("unsupported_all", {"model": "jev", "state": S, "questions": {"b": BOX, **Q}, "videos": [VIDEO],
                         "audio": [AUDIO], "assets": {"p": ASSET}, "images": ["https://example.com/a.png"],
                         "safety_identifier": "u"})
case("unsupported_all_drop", {"model": "jev", "state": S, "questions": {"b": BOX, **Q}, "videos": [VIDEO],
                              "audio": [AUDIO], "assets": {"p": ASSET}, "images": ["https://example.com/a.png"],
                              "safety_identifier": "u"}, model="jev-drop")
case("unsupported_drop_only_box", {"model": "jev", "state": S, "questions": {"b": BOX}, "assets": {"p": ASSET}},
     model="jev-drop")

# extra_headers
case("extra_headers", _with(extra_headers={"x-custom": "  v \t", "typesafe-danger-zone-long-context": "true"}))
case("extra_headers_reserved", _with(extra_headers={"Authorization": "Bearer other", "content-type": "text/plain",
                                                     "x-ok": "1"}))
case("extra_headers_bad_name", _with(extra_headers={"bad name": "v"}))
case("extra_headers_bad_value", _with(extra_headers={"x-a": "caf\u00e9"}))
case("extra_headers_number", _with(extra_headers={"x-a": 1}))
case("extra_headers_list", _with(extra_headers=["x"]))
case("extra_headers_empty", _with(extra_headers={}))
case("extra_headers_drop", _with(extra_headers={"bad name": "v", "x-a": "caf\u00e9", "x-n": 1, "x-ok": "ok"}),
     model="jev-drop")
case("extra_headers_deployment", _with(extra_headers={"x-req": "r"}), model="jev-headers")
case("extra_headers_deployment_null", _with(extra_headers=None), model="jev-headers")
case("extra_headers_deployment_empty", _with(extra_headers={}), model="jev-headers")
case("extra_headers_deployment_only", _with(), model="jev-headers")
case("danger_zone_client", _with(), headers={"typesafe-danger-zone-long-context": "true", "x-other": "o"})

# several errors at once, and the order of the checks after routing
case("errors_many", {"model": "jev", "state": 5, "questions": {"a": {"type": "noul"}, "b": {"type": "x"},
                                                               "c": {"type": "choice"}}})
case("errors_order_headers_first", _with(extra_headers={"bad name": "v"}, safety_identifier=5, images=["bad"]))
case("errors_order_safety_second", _with(safety_identifier=5, images=["bad"], assets=5))
case("errors_order_images_third", _with(images=["bad"], assets=5, audio="bad"))
case("errors_order_assets_fourth", _with(assets=5, audio="bad"))

# --- the response -------------------------------------------------------------------------------
R = lambda answers, **extra: {"model": "jev-1.14.0", "answers": answers,  # noqa: E731
                              "usage": {"input_tokens": 10, "output_tokens": 2}, **extra}
NOUL_A = {"type": "noul", "noul": 0.25}
CHOICE_A = {"type": "choice", "choice": "high", "confidence": 0.75, "probabilities": {"low": 0.25, "high": 0.75}}
SCORE_A = {"type": "score", "score": 1.5, "confidence": 0.5, "legend": {"0": "calm", "1": "mildly annoyed",
                                                                        "2": "angry"},
           "probabilities": {"0": 0.25, "1": 0.25, "2": 0.5}}
case("reply_default", _with())
case("reply_full", _with(), reply=R({"frustration": SCORE_A, "urgency": CHOICE_A, "is_refund_request": NOUL_A},
                                    request_id="r1", extra={"nested": [1, 2.5, None]}))
case("reply_extras_order", _with(), reply={"request_id": "r", "answers": {"is_refund_request": NOUL_A},
                                           "usage": {"cost": 0.001, "input_tokens": 1, "cached_tokens": 5,
                                                     "cache_write_tokens": 2, "output_tokens": 0, "z": None},
                                           "model": "jev", "zz": {"b": 1, "a": 2}})
case("reply_legend_list", _with(), reply=R({"frustration": {**SCORE_A, "legend": ["calm", "mildly", "angry"]}}))
case("reply_legend_list_number", _with(), reply=R({"frustration": {**SCORE_A, "legend": ["calm", 1, "angry"]}}))
case("reply_legend_missing", _with(), reply=R({"frustration": {k: v for k, v in SCORE_A.items() if k != "legend"}}))
case("reply_legend_partial", _with(), reply=R({"frustration": {**SCORE_A, "legend": {"1": {"o": 1}, "9": "x"}}}))
case("reply_legend_object_values", _with(), reply=R({"frustration": {**SCORE_A, "legend": {"0": ["a"], "1": {"b": 2},
                                                                                         "2": "c"}}}))
case("reply_legend_number_value", _with(), reply=R({"frustration": {**SCORE_A, "legend": {"0": 1}}}))
case("reply_score_probabilities", _with(), reply=R({"frustration": {**SCORE_A, "probabilities": {
    "2": 0.5, "5": 0.1, "0": 0.4, "x": 0.0}}}))
case("reply_score_probabilities_empty", _with(), reply=R({"frustration": {**SCORE_A, "probabilities": {}}}))
case("reply_score_labels_objects", _q({"type": "score", "criteria": [{"l": "lo"}, ["mid"], "hi"]}),
     reply=R({"q": {"type": "score", "score": 2, "confidence": 1, "legend": {}, "probabilities": {"0": 0, "1": 1,
                                                                                              "2": 0}}}))
case("reply_choice_not_in_criteria", _with(), reply=R({"urgency": {**CHOICE_A, "choice": "medium",
                                                                   "probabilities": {"medium": 1, "low": 0}}}))
case("reply_choice_confidence_missing", _with(), reply=R({"urgency": {k: v for k, v in CHOICE_A.items()
                                                                      if k != "confidence"}}))
case("reply_choice_confidence_null", _with(), reply=R({"urgency": {**CHOICE_A, "confidence": None}}))
case("reply_score_confidence_missing", _with(), reply=R({"frustration": {k: v for k, v in SCORE_A.items()
                                                                         if k != "confidence"}}))
case("reply_confidence_missing_unknown_question", _with(),
     reply=R({"other": {k: v for k, v in CHOICE_A.items() if k != "confidence"}}))
case("reply_choice_probabilities_missing", _with(), reply=R({"urgency": {k: v for k, v in CHOICE_A.items()
                                                                         if k != "probabilities"}}))
case("reply_choice_bool_keys", _q({"type": "choice", "criteria": {"true": "t", "false": "f"}}),
     reply=R({"q": {"type": "choice", "choice": "true", "confidence": 0.5, "probabilities": {"false": 0.5,
                                                                                            "true": 0.5}}}))
case("reply_choice_number_choice", _with(), reply=R({"urgency": {**CHOICE_A, "choice": 1}}))
case("reply_answer_extras", _with(), reply=R({"is_refund_request": {"why": "w", "type": "noul", "noul": 0.5, "z": 1},
                                              "urgency": {**CHOICE_A, "legend": "x", "evidence": ["e"]}}))
case("reply_unknown_answer", _with(), reply=R({"is_refund_request": NOUL_A, "other": NOUL_A}))
case("reply_unknown_answer_invalid", _with(), reply=R({"is_refund_request": NOUL_A, "other": {"type": "noul"}}))
case("reply_unknown_answer_not_object", _with(), reply=R({"other": "x"}))
case("reply_wrong_type", _with(), reply=R({"is_refund_request": CHOICE_A, "urgency": NOUL_A}))
case("reply_answer_type_missing", _with(), reply=R({"is_refund_request": {"noul": 0.5}}))
case("reply_answer_type_unknown", _with(), reply=R({"is_refund_request": {"type": "refusal"}}))
case("reply_answer_null", _with(), reply=R({"is_refund_request": None}))
case("reply_noul_int", _with(), reply=R({"is_refund_request": {"type": "noul", "noul": 1}}))
case("reply_noul_string", _with(), reply=R({"is_refund_request": {"type": "noul", "noul": "0.5"}}))
case("reply_noul_bool", _with(), reply=R({"is_refund_request": {"type": "noul", "noul": True}}))
case("reply_noul_null", _with(), reply=R({"is_refund_request": {"type": "noul", "noul": None}}))
case("reply_noul_missing", _with(), reply=R({"is_refund_request": {"type": "noul"}}))
case("reply_noul_bad_string", _with(), reply=R({"is_refund_request": {"type": "noul", "noul": "high"}}))
case("reply_floats", _with(), reply=R({
    "is_refund_request": {"type": "noul", "noul": 1e-7},
    "urgency": {"type": "choice", "choice": "low", "confidence": 1e16,
                "probabilities": {"low": 0.1 + 0.2, "high": 1e-5, "x": 0.0001, "y": 123456789.123, "z": -0.0}},
    "frustration": {**SCORE_A, "score": 2.0000000000000004, "probabilities": {"0": 1e22, "1": 5e-324,
                                                                              "2": 1.7976931348623157e308}}}))
case("reply_floats_text", _with(), reply='{"model":"m","answers":{"is_refund_request":{"type":"noul","noul":1E2},'
                                         '"urgency":{"type":"choice","choice":"low","confidence":0.50,'
                                         '"probabilities":{"low":1.0e0,"high":-0}}},"usage":{"input_tokens":1.0,'
                                         '"output_tokens":2,"cost":1E-3,"big":12345678901234567890}}')
case("reply_box", {"model": "jev", "state": "photo", "questions": {"b": BOX, "n": NOUL}}, model="jev-images",
     reply=R({"b": {"type": "box", "box": {"top": 1, "bottom": 2.5, "left": 0, "right": 1, "x": "y"},
                    "confidence": None, "why": "w"}, "n": NOUL_A}))
case("reply_box_confidence_missing", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-images",
     reply=R({"b": {"type": "box", "box": {"top": 1, "bottom": 2, "left": 0, "right": 1}}}))
case("reply_box_bad", {"model": "jev", "state": "photo", "questions": {"b": BOX}}, model="jev-images",
     reply=R({"b": {"type": "box", "box": {"top": 1}, "confidence": 1}}))
case("reply_usage_missing", _with(), reply={"answers": {"is_refund_request": NOUL_A}})
case("reply_usage_null", _with(), reply={"model": None, "answers": {}, "usage": None})
case("reply_usage_empty", _with(), reply={"model": "jev", "answers": {}, "usage": {}})
case("reply_usage_strings", _with(), reply={"answers": {}, "usage": {"input_tokens": "7", "output_tokens": 2.0}})
case("reply_usage_fraction", _with(), reply={"answers": {}, "usage": {"input_tokens": 2.5}})
case("reply_usage_null_tokens", _with(), reply={"answers": {}, "usage": {"input_tokens": None}})
case("reply_usage_bool", _with(), reply={"answers": {}, "usage": {"input_tokens": True, "cost": True}})
case("reply_usage_list", _with(), reply={"answers": {}, "usage": []})
case("reply_model_number", _with(), reply={"model": 5, "answers": {}})
case("reply_model_empty", _with(), reply={"model": "", "answers": {}})
case("reply_answers_missing", _with(), reply={"model": "jev"})
case("reply_answers_list", _with(), reply={"model": "jev", "answers": []})
case("reply_answers_null", _with(), reply={"model": "jev", "answers": None})
case("reply_list", _with(), reply=[{"answers": {}}])
case("reply_string", _with(), reply='"answers"')
case("reply_null", _with(), reply="null")
case("reply_not_json", _with(), reply="<html>")
case("reply_empty", _with(), reply="")
case("reply_trailing", _with(), reply='{"answers":{}} x')
case("reply_unicode", _with(), reply=R({"is_refund_request": {**NOUL_A, "why": "料理 \U0001F600 \u2028 \u007f"}},
                                      note="é"))
case("reply_duplicate_keys", _with(), reply='{"model":"a","answers":{"is_refund_request":{"type":"noul","noul":0.1},'
                                            '"is_refund_request":{"type":"noul","noul":0.9}},"model":"b"}')
N = '{"answers":{"is_refund_request":{"type":"noul","noul":%s}}%s}'
case("reply_nan", _with(), reply=N % ("NaN", ""))
case("reply_infinity", _with(), reply=N % ("-Infinity", ""))
case("reply_nan_in_extras", _with(), reply=N % ("0.5", ',"x":[NaN,Infinity]'))
case("reply_noul_string_nan", _with(), reply=N % ('"nan"', ""))
case("reply_noul_string_inf", _with(), reply=N % ('" -Infinity "', ""))
case("reply_noul_string_underscore", _with(), reply=N % ('"1_0.2_5"', ""))
case("reply_noul_string_bad_underscore", _with(), reply=N % ('"1__0"', ""))
case("reply_noul_string_exponent", _with(), reply=N % ('".5e1"', ""))
case("reply_noul_huge", _with(), reply=N % ("1e400", ""))
case("reply_noul_big_int", _with(), reply=N % ("123456789012345678901234567890", ""))
case("reply_usage_string_float", _with(), reply='{"answers":{},"usage":{"input_tokens":"3.0","output_tokens":"-0"}}')
case("reply_usage_string_fraction", _with(), reply='{"answers":{},"usage":{"input_tokens":"3.5"}}')
case("reply_usage_big", _with(), reply='{"answers":{},"usage":{"input_tokens":9223372036854775807,"output_tokens":0}}')
case("reply_usage_float_big", _with(), reply='{"answers":{},"usage":{"input_tokens":1e3,"output_tokens":-2.0}}')
case("reply_usage_cached", _with(), reply='{"answers":{},"usage":{"cached_tokens":5,"cache_write_tokens":"x"}}')
case("reply_usage_cost_string", _with(), reply='{"answers":{},"usage":{"input_tokens":1,"cost":"0.5"}}')
case("reply_lone_surrogate", _with(), reply='{"answers":{},"note":"\\ud800"}')
case("reply_many_errors", _with(), reply={"model": 5, "answers": {"a": {"type": "noul"}, "b": {"type": "choice"}},
                                          "usage": {"input_tokens": "x"}})
