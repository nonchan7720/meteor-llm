// Package localjev answers TypeSafe System One questions (noul, choice, score) with an ordinary chat model, the way
// LocalJev does: the questions become a classification prompt under internal ids, the model returns probabilities
// in a strict JSON schema, an invalid answer is asked again with what was wrong, and the probabilities become Jev's
// answers (the most probable choice, the expected score, an entropy-based confidence). It does no I/O: Decide asks
// the caller's ChatFunc for each call.
//
// It is ported from LocalJev (https://github.com/githubnext/localjev, MIT License, Copyright (c) 2026 LocalJev
// contributors; third_party/localjev/LICENSE), commit 3f23e36e1a3bff46c7e83e8e3781d3512bc82021 (v0.2.0):
//
//   - src/engine.ts: prepareQuestions (Prepare), buildSystemPrompt and render (SystemPrompt), stateMessage
//     (StateMessage), buildOutputSchema (Schema), the body of Engine.oneGroup (ChatRequest), its reading of the
//     upstream's answer (ReadCompletion, ProtocolError), its retry messages (CorrectionMessages) and
//     MalformedModelOutputError (MalformedOutputError), Engine.groups (Groups), extractJson (ExtractJSON),
//     decodeAnswers with numberProbability and normalizeDistribution (DecodeAnswers, Decode), confidence
//     (Confidence), and Engine.decide (Decide: groups in turn, answers merged, tokens summed).
//   - src/server.ts: requestSeed and stableStringify (RequestSeed); the per-call offsets of Engine (CallSeed).
//   - src/config.ts: the defaults (DefaultConfig).
//   - src/types.ts: the answer shapes (Answer).
//
// The expected values are LocalJev's own: testdata/gen/gen.ts runs LocalJev's code at that commit in Bun's image
// (pinned by digest, offline) and writes the bodies it sends, its answers and errors, and the values of its
// functions to testdata/*.json, which the tests compare this package with.
//
// Not ported: the HTTP server (routes, authentication, /health, /ready and /v1/models, the model names
// localjev-0.2, localjev-latest, jev-latest and jev-preview, request ids), its request validation and error
// statuses (422, 502, 503, 529), the Semaphore and the queue (MAX_INFLIGHT, MAX_QUEUE), the upstream URL, key and
// timeout, and the evaluation framework (scripts/eval). Those are the proxy's.
//
// Differences from LocalJev:
//   - The seed and chat_template_kwargs are sent only when Config asks (LocalJev always sends both, which an upstream
//     such as OpenAI's or Bedrock's may refuse); DefaultConfig sends neither.
//   - A choice or score with one outcome is answered with confidence 1 (LocalJev's validation asks for 2 or more,
//     and its formula divides by ln 1 = 0; LiteLLM's validation lets one through). Prepare checks only what the
//     engine needs; the request's validation is the caller's.
//   - Objects keep the client's JSON order everywhere: the questions, a choice's outcomes, the probabilities, the
//     state. JavaScript puts integer-like keys ("1", "20") first in ascending order, so for a choice labelled "2",
//     "1" LocalJev's outcomes are "1", "2".
//   - RequestSeed sorts an object's keys with ICU's collation, as LocalJev's localeCompare, only when all of them are
//     ASCII; an object with any other key is sorted by UTF-16 code units, so its seed can differ.
//   - Confidence uses Go's math.Log, which can differ from the JavaScript engine's in the last bit, so a confidence
//     can differ in its last digit.
//   - When the model's object is not JSON, the error (sent back to the model, and in MalformedOutputError) is
//     "JSON Parse error: " and Go's reason, not the JavaScript engine's.
//   - JSON is read with Go: an unpaired surrogate escape (\ud800) in a string becomes U+FFFD, where JavaScript keeps
//     it (and writes it back as \ud800).
//   - A fractional token count is dropped; JavaScript adds it.
package localjev
