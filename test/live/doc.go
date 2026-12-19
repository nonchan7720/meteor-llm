// Package live runs meteor-llm against real models with no API key. freellmpool (test/live/pool)
// pools free providers behind one OpenAI-compatible endpoint; the tests (build tag live) send the
// Responses API, and the Messages API bridged to it, through meteor-llm with a virtual key, and run
// the Codex CLI (test/live/codex) and Claude Code (test/live/claude) against meteor-llm.
//
// A free provider can be down or rate-limited, and a model answers differently each time: a request
// is tried three times, and when it never succeeds the test is skipped if freellmpool fails a plain
// request sent to it directly (the upstream's failure), and fails otherwise (meteor-llm's).
//
// Run them with `mise run test:live` (needs the internet). METEOR_LIVE_MODEL is freellmpool's model
// (default kilo/openrouter/free).
package live
