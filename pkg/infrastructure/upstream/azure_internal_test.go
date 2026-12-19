package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// fakeCredential hands out numbered tokens that expire after ttl.
type fakeCredential struct {
	ttl    time.Duration
	err    error
	calls  atomic.Int32
	mu     sync.Mutex
	scopes []string
}

func (f *fakeCredential) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	n := f.calls.Add(1)
	f.mu.Lock()
	f.scopes = append(f.scopes, opts.Scopes...)
	f.mu.Unlock()
	if f.err != nil {
		return azcore.AccessToken{}, f.err
	}
	return azcore.AccessToken{Token: fmt.Sprintf("tok-%d", n), ExpiresOn: time.Now().Add(f.ttl)}, nil
}

func gatewayWith(cred *fakeCredential, made *[]llm.Azure) *Gateway {
	g := New(http.DefaultClient)
	g.azure.newCredential = func(az llm.Azure, _ *http.Client) (azcore.TokenCredential, error) {
		if made != nil {
			*made = append(*made, az)
		}
		return cred, nil
	}
	return g
}

func TestAzureTokenOrder(t *testing.T) {
	sp := llm.Azure{TenantID: "t", ClientID: "c", ClientSecret: "s"}
	for _, c := range []struct {
		name string
		az   llm.Azure
		want string
	}{
		{"none", llm.Azure{}, ""},
		{"static token", llm.Azure{ADToken: "static"}, "static"},
		// LiteLLM's get_azure_ad_token: a service principal's provider wins over a static token
		{"service principal over static token", llm.Azure{TenantID: "t", ClientID: "c", ClientSecret: "s", ADToken: "static"}, "tok-1"},
		{"service principal", sp, "tok-1"},
		{"incomplete service principal", llm.Azure{TenantID: "t", ClientID: "c"}, ""},
		{"token refresh", llm.Azure{TokenRefresh: true}, "tok-1"},
		// the refresh provider is only asked when the deployment has no token of its own
		{"static token over token refresh", llm.Azure{ADToken: "static", TokenRefresh: true}, "static"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := gatewayWith(&fakeCredential{ttl: time.Hour}, nil)
			got, err := g.azure.token(context.Background(), c.az, http.DefaultClient)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("token %q, want %q", got, c.want)
			}
		})
	}
}

func TestAzureTokenIsKeptUntilItNearlyExpires(t *testing.T) {
	cred := &fakeCredential{ttl: time.Hour}
	var made []llm.Azure
	g := gatewayWith(cred, &made)
	az := llm.Azure{TenantID: "t", ClientID: "c", ClientSecret: "s", Scope: "api://custom/.default"}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if tok, err := g.azure.token(context.Background(), az, http.DefaultClient); err != nil || tok != "tok-1" {
				t.Errorf("token %q, %v", tok, err)
			}
		})
	}
	wg.Wait()
	if n := cred.calls.Load(); n != 1 {
		t.Errorf("asked Entra ID %d times, want once", n)
	}
	if len(made) != 1 {
		t.Errorf("made %d credentials, want 1", len(made))
	}
	if cred.scopes[0] != "api://custom/.default" {
		t.Errorf("scope %q", cred.scopes[0])
	}

	// a token that expires within the refresh margin is replaced
	soon := &fakeCredential{ttl: time.Minute}
	g = gatewayWith(soon, nil)
	for range 2 {
		if _, err := g.azure.token(context.Background(), llm.Azure{TokenRefresh: true}, http.DefaultClient); err != nil {
			t.Fatal(err)
		}
	}
	if n := soon.calls.Load(); n != 2 {
		t.Errorf("asked Entra ID %d times for a token about to expire, want 2", n)
	}
	if soon.scopes[0] != llm.DefaultAzureScope {
		t.Errorf("default scope %q", soon.scopes[0])
	}
}

func TestAzureTokenFailure(t *testing.T) {
	g := gatewayWith(&fakeCredential{err: errors.New("no managed identity endpoint")}, nil)
	_, err := g.azure.token(context.Background(), llm.Azure{TokenRefresh: true}, http.DefaultClient)
	se, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || se.StatusCode != http.StatusInternalServerError || !strings.HasPrefix(se.Message, "Failed to get Azure AD token: ") {
		t.Errorf("error %#v", err)
	}
}

// fakeEntra is a Microsoft Entra ID token endpoint for one tenant, as the Azure SDK reaches it: it
// answers the OpenID configuration and issues tokens to the client credentials it knows.
func fakeEntra(t *testing.T, tenant, clientID, secret string) (*httptest.Server, *atomic.Int32, *[]url.Values) {
	t.Helper()
	var issued atomic.Int32
	var forms []url.Values
	var mu sync.Mutex
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		authority := srv.URL + "/" + tenant
		switch {
		case strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_endpoint":         authority + "/oauth2/v2.0/token",
				"authorization_endpoint": authority + "/oauth2/v2.0/authorize",
				"issuer":                 authority + "/v2.0",
			})
		case strings.HasSuffix(r.URL.Path, "/discovery/instance"):
			_ = json.NewEncoder(w).Encode(map[string]any{"tenant_discovery_endpoint": authority + "/v2.0/.well-known/openid-configuration"})
		case r.URL.Path == "/"+tenant+"/oauth2/v2.0/token":
			b, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(b))
			mu.Lock()
			forms = append(forms, form)
			mu.Unlock()
			if form.Get("client_id") != clientID || form.Get("client_secret") != secret {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": "invalid_client",
					"error_description": "AADSTS7000215: Invalid client secret provided. Ensure the secret being sent in the request is the client secret value. " +
						"Trace ID: 0b5d2f4e-1111-2222-3333-444455556666",
					"error_codes": []int{7000215},
				})
				return
			}
			n := issued.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "expires_in": 3600, "access_token": fmt.Sprintf("entra-%d", n)})
		default:
			t.Errorf("unexpected Entra ID request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &issued, &forms
}

// toHost sends the requests for one host to another address.
type toHost struct {
	next     http.RoundTripper
	from, to string
}

func (h toHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == h.from {
		r = r.Clone(r.Context())
		r.URL.Host, r.Host = h.to, h.to
	}
	return h.next.RoundTrip(r)
}

// TestAzureClientSecretThroughTheSDK gets a service principal's token with the Azure SDK itself
// (azidentity's ClientSecretCredential) from a fake Microsoft Entra ID, and sends it to Azure OpenAI.
func TestAzureClientSecretThroughTheSDK(t *testing.T) {
	entra, issued, forms := fakeEntra(t, "tenant-1", "client-1", "secret-1")
	t.Setenv("AZURE_AUTHORITY_HOST", entra.URL)
	var auth []string
	az := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization")+"|"+r.Header.Get("Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1"}`))
	}))
	t.Cleanup(az.Close)
	// one client trusts both test servers' certificates (they share httptest's), and sends the SDK's
	// instance discovery (login.microsoftonline.com) to the fake Entra ID
	client := entra.Client()
	client.Transport = toHost{client.Transport, "login.microsoftonline.com", entra.Listener.Addr().String()}
	g := New(client)
	d := llm.Deployment{Provider: llm.ProviderAzure, UpstreamModel: "dep", APIBase: az.URL,
		Azure: llm.Azure{TenantID: "tenant-1", ClientID: "client-1", ClientSecret: "secret-1"}}
	for range 3 {
		resp, err := g.Send(context.Background(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: "/responses", Body: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if n := issued.Load(); n != 1 {
		t.Errorf("Entra ID issued %d tokens, want 1", n)
	}
	for _, a := range auth {
		if a != "Bearer entra-1|" {
			t.Errorf("sent Authorization|api-key %q", a)
		}
	}
	if len(*forms) == 0 || !strings.HasPrefix((*forms)[0].Get("scope"), llm.DefaultAzureScope+" ") || (*forms)[0].Get("grant_type") != "client_credentials" {
		t.Errorf("token request %v", *forms)
	}

	// a refused secret is the caller's 401, its trace id redacted (LiteLLM's EntraRejectionError)
	d.Azure.ClientSecret = "wrong"
	_, err := g.Send(context.Background(), llm.UpstreamRequest{Deployment: d, Method: http.MethodPost, Path: "/responses", Body: []byte(`{}`)})
	se, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || se.StatusCode != http.StatusUnauthorized || se.Class != "AuthenticationError" {
		t.Fatalf("error %v", err)
	}
	if want := "Failed to get Azure AD token: AADSTS7000215: Invalid client secret provided."; se.Message != want {
		t.Errorf("message %q, want %q", se.Message, want)
	}
}
