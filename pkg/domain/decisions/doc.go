// Package decisions is the System One API of LiteLLM's decisions endpoints (POST /v1/systemone):
// what a request must be, what is sent upstream, and what the client gets back. It does no I/O.
//
// A call goes through it as LiteLLM's proxy takes one:
//
//	body, err := ParseBody(data)          // a JSON object
//	err = body.CheckBeforeRouting()       // before routing: state and questions
//	// route on body.Model()
//	req, err := body.Validate(opts)       // the routed call's checks
//	// the deployment's API key (LiteLLM: AuthenticationError when it has none)
//	call, err := req.Prepare()            // what the deployment does not take
//	// POST call.UpstreamBody() with RequestHeaders(call.Headers(), key)
//	resp, err := call.ParseResponse(reply) // the client's body, resp.Body
//
// LiteLLM logs one message for the call once it is routed, {"role": "user", "content":
// body.LogContent()}, and the tokens of resp.Usage.Tokens(); the requests CheckBeforeRouting
// refuses are not logged.
//
// # Ported from LiteLLM v1.113.0
//
//   - litellm/types/decisions.py: DecisionsRequestBody and its questions (NoulQuestion,
//     ChoiceQuestion, ScoreQuestion, BoxQuestion), images, assets and audio and video clips, and
//     DecisionsResponse with its answers (NoulAnswer, ChoiceAnswer, ScoreAnswer, BoxAnswer) and
//     DecisionsUsage, as pydantic validates them (lax numbers, the patterns as Rust's regex reads
//     them, the members of a model in its order and then the others in the client's).
//   - litellm/proxy/decisions_endpoints/endpoints.py: _fields_checked_before_routing and the
//     endpoint's DecisionsRequestBody check (Body.CheckBeforeRouting).
//   - litellm/decisions/call.py: SystemOneRequestFields, _request_safety_identifier,
//     _request_images, _request_assets, reject_other_format and the body's check in prepare_call
//     (Body.Validate); _request_extra_headers, _strict_extra_headers, _header_label and
//     decisions_outbound_headers (ExtraHeaders, MergeHeaders); _DeploymentCapabilities, _resolved_support,
//     _takes_audio and _takes_videos (Deployment); _unsupported_params,
//     _without_unsupported_params and _provider_ir_request (Request.Prepare); _caller_answers
//     (Call.ParseResponse); _logged_request_message and log_caller_request (Body.LogContent).
//   - litellm/cost_calculator.py: _decisions_usage's token counts (Usage.Tokens).
//   - litellm/llms/base_llm/decisions/transformation.py: systemone_request_to_ir,
//     ir_to_systemone_request and _systemone_question (Call.UpstreamBody);
//     _normalize_systemone_response, parse_systemone_response, systemone_response_to_ir,
//     _ir_answer, _ir_choice_answer, _ir_score_answer, _systemone_answer,
//     ir_to_systemone_response and transform_decisions_response's confidence check
//     (Call.ParseResponse); BaseDecisionsConfig.validate_environment (RequestHeaders) and
//     supports_audio_input and supports_video_input (Deployment).
//   - litellm/proxy/litellm_pre_call_utils.py: add_provider_specific_headers_to_request's
//     typesafe-danger-zone-* headers (DangerZoneHeaders).
//   - litellm/llms/typesafe/decisions/transformation.py: supports_assets and
//     supports_box_questions, and the typesafe models of the bundled model map (TypeSafeCatalog).
//
// The bodies are written byte for byte as LiteLLM writes them: the upstream body as httpx does
// (compact, UTF-8, Python's float repr), the logged message as json.dumps does (ASCII only), and
// the client's response as the proxy's ORJSONResponse does (orjson's floats, NaN and infinities as
// null).
//
// LocalJev (ProviderLocalJev) is meteor-llm's own provider of the API, so it is no port: it takes
// the same requests and none of the parameters TypeSafe takes on opt-in (images, assets, box
// questions, audio, videos, safety_identifier). Call.State and Call.Questions give it the call.
//
// # Not ported
//
//   - The OpenAI Decisions format (input messages, the OpenAI response) and its IR messages:
//     a body with input is refused, as LiteLLM's System One endpoint refuses it.
//   - Inlining remote images and checking their count, size and type: TypeSafe's System One API
//     takes no images, so a request never gets there.
//   - Input limits, long-context headers, prompt caching, the API base and key, the upstream call
//     and the mapping of its failures, pricing and the health check: the caller's.
//   - JSON LiteLLM's proxy fails to read: a body that is no JSON (the proxy's "Invalid JSON
//     payload", whose message the caller writes), a state with a number too large for a float
//     (httpx refuses to send it: APIConnectionError, 500; UpstreamBody writes Infinity), and a
//     response with an integer beyond 64 bits (orjson fails to write it; ParseResponse refuses
//     usage tokens beyond int64 and writes other members as they are).
package decisions
