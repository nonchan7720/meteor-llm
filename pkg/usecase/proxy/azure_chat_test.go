package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

// azureMessagesCase is a case of pkg/domain/translate/azurechat/testdata/messages.json: a Messages
// request on an Azure deployment, through litellm.anthropic.messages.acreate as LiteLLM's proxy
// makes it, with what LiteLLM sent Azure and what its client got.
type azureMessagesCase struct {
	Name       string           `json:"name"`
	Deployment string           `json:"deployment"`
	APIVersion string           `json:"api_version"`
	Body       map[string]any   `json:"body"`
	Reply      json.RawMessage  `json:"reply"`
	Status     int              `json:"status"`
	Events     []map[string]any `json:"events"`
	Want       struct {
		Response map[string]any `json:"response"`
		Events   []struct {
			Event string         `json:"event"`
			Data  map[string]any `json:"data"`
		} `json:"events"`
		Error *struct {
			Class  string `json:"class"`
			Status int    `json:"status"`
			Detail string `json:"detail"`
		} `json:"error"`
		Upstream struct {
			Path    string            `json:"path"`
			Headers map[string]string `json:"headers"`
			Body    map[string]any    `json:"body"`
		} `json:"upstream"`
	} `json:"want"`
}

// azureUpstream is Azure as the golden's recorder answered: the case's reply, or its stream, to
// every request, and the first request kept.
type azureUpstream struct {
	mu    sync.Mutex
	first *http.Request
	body  []byte
	c     azureMessagesCase
}

func (u *azureUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	if u.first == nil {
		u.first, u.body = r.Clone(context.Background()), b
	}
	u.mu.Unlock()
	if u.c.Events != nil {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range u.c.Events {
			data, _ := json.Marshal(e)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(max(u.c.Status, http.StatusOK))
	_, _ = w.Write(u.c.Reply)
}

// TestAzureMessagesThroughChatCompletionsMatchLiteLLM serves each Messages request on an Azure
// deployment through the proxy and the gateway, and checks what reaches Azure and what the client
// gets against LiteLLM's.
func TestAzureMessagesThroughChatCompletionsMatchLiteLLM(t *testing.T) {
	raw, err := os.ReadFile("../../domain/translate/azurechat/testdata/messages.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []azureMessagesCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("messages.json has no cases")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			up := &azureUpstream{c: c}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			d := llm.Deployment{ModelName: "client-model", ID: "az-chat", Provider: llm.ProviderAzure, UpstreamModel: c.Deployment,
				APIBase: srv.URL, APIKey: "sk-azure", Azure: llm.Azure{APIVersion: c.APIVersion}}
			e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{d}))
			gw := upstream.New(srv.Client())
			e.gw.reply = gw.Send
			body, _ := json.Marshal(c.Body)
			w, err := e.create(t, hook.CallTypeAnthropicMessages, string(body))
			checkAzureUpstream(t, up, c)
			switch {
			case c.Want.Error != nil:
				if he, ok := errors.AsType[*hook.HTTPError](err); ok {
					// a call the proxy refuses: its message is the proxy's own (the translation's
					// golden messages hold it), the status and class LiteLLM's
					if he.StatusCode != c.Want.Error.Status || he.Class != c.Want.Error.Class {
						t.Errorf("refused %d %s, LiteLLM %d %s", he.StatusCode, he.Class, c.Want.Error.Status, c.Want.Error.Class)
					}
					return
				}
				svc, ok := errors.AsType[*hook.ServiceError](err)
				if !ok {
					t.Fatalf("error %v (%T), LiteLLM's %+v", err, err, *c.Want.Error)
				}
				if svc.StatusCode != c.Want.Error.Status || svc.Class != c.Want.Error.Class || svc.Message != c.Want.Error.Detail {
					t.Errorf("error %d %s %q\nLiteLLM's %d %s %q", svc.StatusCode, svc.Class, svc.Message,
						c.Want.Error.Status, c.Want.Error.Class, c.Want.Error.Detail)
				}
			case err != nil:
				t.Fatal(err)
			case c.Want.Events != nil:
				got := sseFrames(t, w.Body.Bytes())
				if len(got) != len(c.Want.Events) {
					t.Fatalf("%d events, LiteLLM's %d:\n%s", len(got), len(c.Want.Events), w.Body.Bytes())
				}
				for i, want := range c.Want.Events {
					if want.Event == "message_start" {
						// the message's id is a new uuid
						delete(want.Data["message"].(map[string]any), "id")
						delete(got[i].Data["message"].(map[string]any), "id")
					}
					if got[i].Event != want.Event || !reflect.DeepEqual(normalized(t, got[i].Data), normalized(t, want.Data)) {
						t.Errorf("event %d: %s %v\nLiteLLM's %s %v", i, got[i].Event, got[i].Data, want.Event, want.Data)
					}
				}
			default:
				got := decode(t, w.Body.Bytes())
				if !reflect.DeepEqual(normalized(t, got), normalized(t, c.Want.Response)) {
					t.Errorf("response %v\nLiteLLM's %v", got, c.Want.Response)
				}
			}
		})
	}
}

func checkAzureUpstream(t *testing.T, up *azureUpstream, c azureMessagesCase) {
	t.Helper()
	up.mu.Lock()
	defer up.mu.Unlock()
	if c.Want.Upstream.Path == "" {
		if up.first != nil {
			t.Errorf("sent %s, LiteLLM sent nothing", up.first.URL)
		}
		return
	}
	if up.first == nil {
		t.Fatal("nothing sent to Azure")
	}
	if got := up.first.URL.RequestURI(); got != c.Want.Upstream.Path {
		t.Errorf("sent to %s, LiteLLM to %s", got, c.Want.Upstream.Path)
	}
	for _, k := range []string{"api-key", "authorization"} {
		if got, want := up.first.Header.Get(k), c.Want.Upstream.Headers[k]; got != want {
			t.Errorf("%s %q, LiteLLM's %q", k, got, want)
		}
	}
	var body map[string]any
	if err := json.Unmarshal(up.body, &body); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(normalized(t, body), normalized(t, c.Want.Upstream.Body)) {
		t.Errorf("body %s\nLiteLLM's %v", up.body, c.Want.Upstream.Body)
	}
}

type sseFrame struct {
	Event string
	Data  map[string]any
}

func sseFrames(t *testing.T, raw []byte) []sseFrame {
	t.Helper()
	var out []sseFrame
	for frame := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n\n") {
		var f sseFrame
		for line := range strings.SplitSeq(frame, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				f.Event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &f.Data); err != nil {
					t.Fatalf("%v: %s", err, line)
				}
			}
		}
		out = append(out, f)
	}
	return out
}

// normalized is v through JSON, numbers as float64.
func normalized(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}
