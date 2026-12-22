//go:build compat

package compat_test

import (
	"fmt"
	"strings"
	"testing"
)

// callAs is a call authenticated with the key, whose log is compared.
func callAs(name, key, path, body string, header map[string]string, replies ...reply) keyStep {
	h := map[string]string{"Authorization": "Bearer " + key}
	for k, v := range header {
		h[k] = v
	}
	return keyStep{name: name, req: clientRequest{Path: path, Body: body, NoAuth: true, Header: h}, replies: replies, logs: 1}
}

// answered is anthropicText with the message id id.
func answered(id string) reply {
	return jsonReply(strings.Replace(anthropicText, "msg_up_1", id, 1))
}

func continues(id string) string {
	return fmt.Sprintf(`"thread":{"type":"continue","previous_message_id":%q}`, id)
}

// TestMessageThreads: a virtual key continues the threads of its own messages alone, and compares with
// its own messages alone (LiteLLM's MessageThreadOwnership).
func TestMessageThreads(t *testing.T) {
	inLane(t, &keysLane)
	alice, bob := keyOf(keyAlice, "alice"), keyOf(keyBob, "bob")
	runKeyScenarios(t, []keyScenario{
		{name: "native", steps: []keyStep{
			alice, bob,
			callAs("alice creates", keyAlice, "/v1/messages", threadMessage("claude-native", createThread), nil, answered("msg_native_1")),
			callAs("alice continues", keyAlice, "/v1/messages", threadMessage("claude-native", continues("msg_native_1")), nil, answered("msg_native_2")),
			callAs("bob continues alice's", keyBob, "/v1/messages", threadMessage("claude-native", continues("msg_native_1")), nil, answered("msg_native_3")),
		}},
	})
}
