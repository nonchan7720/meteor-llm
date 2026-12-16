// Package compat compares meteor-llm with LiteLLM: its tests (build tag compat) run the same
// requests through LiteLLM's official container image and meteor-llm, each in front of its own
// scripted upstream, and compare what the upstream received, what the client got and what the
// generic_api callback logged.
//
// Run them with `mise run test:compat` (Docker must be running). METEOR_COMPAT_LITELLM_IMAGE
// overrides the image; METEOR_COMPAT_LITELLM_URL points at a LiteLLM that is already running
// instead (its upstream and log endpoints must then be the ones the tests print).
package compat
