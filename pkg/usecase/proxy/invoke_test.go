package proxy_test

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// A call to InvokeModel for a model that names no provider fails unsent: a parameter the invoke
// route does not take is refused first (unless it is dropped), else the model is not found.
func TestUnknownInvokeProvider(t *testing.T) {
	t.Parallel()
	up := &scripted{}
	srv := httptest.NewServer(up)
	t.Cleanup(srv.Close)
	const messages = `"messages":[{"role":"user","content":"hi"}]`
	for _, c := range []struct {
		ct     hook.CallType
		body   string
		status int
		class  string
	}{
		{hook.CallTypeCompletion, `{"model":"p",` + messages + `}`, 404, "NotFoundError"},
		{hook.CallTypeCompletion, `{"model":"p","seed":3,` + messages + `}`, 400, "UnsupportedParamsError"},
		{hook.CallTypeCompletion, `{"model":"p","seed":3,"drop_params":true,` + messages + `}`, 404, "NotFoundError"},
		{hook.CallTypeAnthropicMessages, `{"model":"p","max_tokens":5,` + messages + `}`, 404, "NotFoundError"},
		{hook.CallTypeAnthropicMessages, `{"model":"p","max_tokens":5,"temperature":0.5,` + messages + `}`, 400, "UnsupportedParamsError"},
		{hook.CallTypeResponses, `{"model":"p","input":"hi"}`, 404, "NotFoundError"},
		{hook.CallTypeResponses, `{"model":"p","input":"hi","temperature":0.5}`, 400, "UnsupportedParamsError"},
	} {
		// a proxy of its own, as the 404 cools the deployment down
		e := systemOneEnv(t, srv, router.DefaultSettings(), llm.Deployment{ModelName: "p", ID: "p", Provider: llm.ProviderBedrock,
			UpstreamModel: "invoke/arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc123"})
		_, err := e.create(t, c.ct, c.body)
		var status int
		var class string
		if e, ok := errors.AsType[*hook.HTTPError](err); ok {
			status, class = e.StatusCode, e.Class
		}
		if e, ok := errors.AsType[*hook.ServiceError](err); ok {
			status, class = e.StatusCode, e.Class
		}
		if status != c.status || class != c.class {
			t.Errorf("%s %s: %v", c.ct, c.body, err)
		}
	}
	if n := len(up.requests()); n != 0 {
		t.Errorf("%d calls", n)
	}
}
