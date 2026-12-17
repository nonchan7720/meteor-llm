// Package router serves a call from the deployments of a model group, as LiteLLM's Router does: it
// picks a deployment (simple-shuffle by weight, rpm or tpm, within the lowest order), retries a
// failure (at once on another deployment, else after a backoff), falls back to other groups when the
// retries run out, and cools a failing deployment down so the next calls go elsewhere.
//
// The wire behaviour follows LiteLLM (which failures are retried, which fallbacks apply, the cooldown
// rule, the 429 when no deployment is left); the messages are meteor-llm's own.
package router
