// Package compat compares meteor-llm with LiteLLM: its tests (build tag compat) run the same
// requests through LiteLLM's official container image and meteor-llm, each in front of its own
// scripted upstream, and compare what the upstream received, what the client got and what the
// generic_api callback logged. A second pair stores virtual keys (LiteLLM in PostgreSQL, meteor-llm
// in SQLite) for the /key routes and the keys' authentication.
//
// Run them with `mise run test:compat` (Docker must be running). METEOR_COMPAT_LITELLM_IMAGE
// overrides the image. METEOR_COMPAT_LITELLM_URL (METEOR_COMPAT_LITELLM_DB_URL for the one with a
// database) points at a LiteLLM that is already running instead: its upstream and log endpoints must
// then be the ones the tests print, and its master key METEOR_COMPAT_MASTER_KEY.
// METEOR_COMPAT_KEEP_LOGS=<path> keeps LiteLLM's logs in <path>.<name>.
package compat
