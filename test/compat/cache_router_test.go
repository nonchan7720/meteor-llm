//go:build compat

package compat_test

import (
	"fmt"
	"net/http"
	"testing"
)

// TestResponseCacheRouted compares the response cache behind the router: LiteLLM looks a call up once
// its router picked a deployment, on every attempt, so an attempt is looked up (and its answer stored)
// under the group it is made on, a hit is the picked deployment's, and a call no deployment may take
// gets no hit. (An auto router's calls are in TestResponseCache.)
func TestResponseCacheRouted(t *testing.T) {
	inLane(t, &keysLane)
	const (
		responses, chat, messages = "/v1/responses", "/v1/chat/completions", "/v1/messages"
		stream                    = `,"stream":true`
		backup                    = `,"fallbacks":["router-backup"]`
		claudeBackup              = `,"fallbacks":["claude-sonnet"]`
		byUsage                   = `,"routing_strategy":"usage-based-routing-v2"`
		cached                    = `,"cache":{"use-cache":true},"num_retries":0}`
	)
	body := func(path, group, input, extra string) string {
		content := fmt.Sprintf(`"messages":[{"role":"user","content":%q}]`, input)
		switch path {
		case responses:
			content = fmt.Sprintf(`"input":%q`, input)
		case messages:
			content = `"max_tokens":64,` + content
		}
		return fmt.Sprintf(`{"model":%q,%s%s`, group, content, extra) + cached
	}
	e500 := errorReply(http.StatusInternalServerError, openAIError500, nil)
	e429 := errorReply(http.StatusTooManyRequests, openAIError429, map[string]string{"retry-after": "30"})
	answers := []struct {
		name, path, extra string
		reply             reply
		// keyed is an API whose log names the hit's entry, which is the virtual key's own (see
		// cachedAs): the logs of a hit that follows a failure are not compared, as cachedAs leaves the
		// entry out of the first log alone. The entry's key is checked in pkg/domain/responsecache.
		keyed bool
	}{
		{"responses", responses, "", jsonReply(openAIText), true},
		{"responses-stream", responses, stream, streamReply(openAIStream), false},
		{"chat", chat, "", jsonReply(openAIChatText), true},
		{"chat-stream", chat, stream, streamReply(openAIChatStream), false},
		// on Anthropic deployments: a Messages call translated for another logs other parameters
		{"messages", messages, "", jsonReply(anthropicText), false},
		{"messages-stream", messages, stream, streamReply(anthropicStream), false},
	}
	alice := keyOf(keyAlice, "alice")
	call := func(path, body string, logs int, replies ...reply) keyStep {
		return cachedAs(keyAlice, path, body, logs, replies...)
	}
	var scenarios []keyScenario
	for _, a := range answers {
		later := 2
		if a.keyed {
			later = 0
		}
		first, second, to, failed := "router-solo", "router-backup", "", e500
		if a.path == messages {
			first, second, to = "router-client-fallback", "claude-sonnet", claudeBackup
			failed = errorReply(http.StatusInternalServerError, anthropicError500, nil)
		}
		list := fmt.Sprintf(`,"fallbacks":[%q]`, second)
		ask := func(group, input, extra string, logs int, replies ...reply) keyStep {
			return call(a.path, body(a.path, group, input, a.extra+extra), logs, replies...)
		}
		scenarios = append(scenarios,
			keyScenario{name: "fallback/" + a.name, steps: []keyStep{
				alice,
				// the group asked for fails each time: the fallback's answer is kept as the fallback's
				ask(first, "cached fallback", to, 2, failed, a.reply),
				ask(first, "cached fallback", to, later, failed),
				ask(second, "cached fallback", "", 1),
				ask(first, "cached fallback", to, 1, a.reply),
				ask(first, "cached fallback", to, 1),
			}},
			keyScenario{name: "limits/" + a.name, steps: []keyStep{
				alice,
				// a group over its limits is not asked: its fallback is, and is looked up
				ask("router-usage-tpm", "cached limit", byUsage, 1),
				ask("router-usage-tpm", "cached limit", byUsage+list, 2, a.reply),
				ask("router-usage-tpm", "cached limit", byUsage+list, later),
				// one picked, and over its limit then
				ask("router-count-refused", "cached limit", byUsage+list, later),
			}},
		)
		if a.path == messages {
			continue
		}
		scenarios = append(scenarios,
			keyScenario{name: "nested/" + a.name, steps: []keyStep{
				alice,
				ask("router-nest-c", "cached nested", "", 1, a.reply),
				ask("router-nest-a", "cached nested", "", later, e500, e500),
			}},
			keyScenario{name: "order/" + a.name, steps: []keyStep{
				alice,
				// the second tier answered; the hit is the first's
				ask("tier-order", "cached order", "", 2, e500, a.reply),
				ask("tier-order", "cached order", "", 1),
			}},
			keyScenario{name: "weight/" + a.name, steps: []keyStep{
				alice,
				// the group's second deployment has all its weight
				ask("router-weight", "cached weight", "", 1, a.reply),
				ask("router-weight", "cached weight", "", 1),
			}},
		)
	}
	overridden := `,"temperature":1,"fallbacks":[{"model":"router-backup","temperature":0.5}]`
	added := `,"fallbacks":[{"model":"router-backup","temperature":0.5}]`
	unkept := `,"fallbacks":[{"model":"router-backup","cache":{"no-store":true,"use-cache":true}}]`
	cut, early := streamReply(cutStream(openAIStream, 5, openAIStreamError)), streamReply(cutStream(openAIStream, 2, openAIStreamError))
	// takes both deployments of router-cool out, each at its 429
	const coolDown = `{"model":"router-cool","input":"cool down","cooldown_time":60,"num_retries":1,"fallbacks":["router-backup"]}`
	overloaded := streamReply(cutStream(anthropicStream, 1, anthropicStreamOverloaded))
	scenarios = append(scenarios,
		keyScenario{name: "fallback-params", steps: []keyStep{
			alice,
			// the parameters a fallback overrides are in its key, and its cache controls apply
			call(chat, body(chat, "router-cut", "cached params", overridden), 2, e500, jsonReply(openAIChatText)),
			call(chat, body(chat, "router-cut", "cached params", overridden), 0, e500),
			call(chat, body(chat, "router-backup", "cached params", ""), 1, jsonReply(openAIChatText)),
			call(chat, body(chat, "router-backup", "cached params", `,"temperature":0.5`), 1),
			call(responses, body(responses, "router-cut", "cached params", added), 2, e500, jsonReply(openAIText)),
			call(responses, body(responses, "router-backup", "cached params", `,"temperature":0.5`), 1),
			call(chat, body(chat, "router-cut", "cached not kept", unkept), 2, e500, jsonReply(openAIChatText)),
			call(chat, body(chat, "router-cut", "cached not kept", unkept), 2, e500, jsonReply(openAIChatText)),
		}},
		keyScenario{name: "continued", steps: []keyStep{
			alice,
			// a stream cut after text is continued by a fallback: the continuation is kept, not the
			// call's answer
			call(responses, body(responses, "router-cut", "cached cut", stream+backup), 2, cut, streamReply(openAIStreamBackup)),
			call(responses, body(responses, "router-cut", "cached cut", stream+backup), 2, cut),
			call(responses, body(responses, "router-cut", "cached cut", stream+backup), 1, streamReply(openAIStream)),
			call(responses, body(responses, "router-cut", "cached cut", stream+backup), 1),
		}},
		keyScenario{name: "cut-early", steps: []keyStep{
			alice,
			call(responses, body(responses, "router-cut", "cached early cut", stream+backup), 2, early, streamReply(openAIStreamBackup)),
			call(responses, body(responses, "router-cut", "cached early cut", stream+backup), 2, early),
			call(messages, body(messages, "router-cut-claude", "cached early cut", stream+claudeBackup), 2, overloaded, streamReply(anthropicStream)),
			call(messages, body(messages, "router-cut-claude", "cached early cut", stream+claudeBackup), 2, overloaded),
		}},
		keyScenario{name: "cooling", steps: []keyStep{
			alice,
			// what a group answered is not given while every deployment of it cools down
			call(responses, body(responses, "router-cool", "cached cooling", ""), 1, jsonReply(openAIText)),
			call(chat, body(chat, "router-cool", "cached cooling", ""), 1, jsonReply(openAIChatText)),
			call(responses, body(responses, "router-cool", "cached cooling", ""), 1),
			call(responses, coolDown, 2, e429, e429, jsonReply(openAIText)),
			call(responses, body(responses, "router-cool", "cached cooling", ""), 1),
			call(chat, body(chat, "router-cool", "cached cooling", ""), 1),
			// LiteLLM logs the refused pick in the background, by when the fallback may have changed
			// what it logs (its row names the group or the fallback, by the run): the logs are not
			// compared here. The row is compared in the limits scenarios.
			call(chat, body(chat, "router-cool", "cached cooling", stream+backup), 0, streamReply(openAIChatStream)),
			call(chat, body(chat, "router-cool", "cached cooling", stream+backup), 0),
			call(messages, body(messages, "router-cool", "cached cooling", claudeBackup), 0, jsonReply(anthropicText)),
			call(messages, body(messages, "router-cool", "cached cooling", claudeBackup), 0),
			call(responses, body(responses, "router-cool", "cached cooling", stream+backup), 0, streamReply(openAIStream)),
			call(responses, body(responses, "router-cool", "cached cooling", stream+backup), 0),
		}},
	)
	runKeyScenarios(t, scenarios)
}
