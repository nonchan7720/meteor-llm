package secret_test

import (
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/secret"
)

func TestIn(t *testing.T) {
	n := func(prefix string, n int) string { return prefix + strings.Repeat("a1", n)[:n] }
	for _, s := range []string{
		n("sk-", 14), "call " + n("sk-proj-", 20), "\xe9" + n("sk-", 14), n("sk_live_", 24), n("AKIA", 0) + "IOSFODNN7EXAMPLE",
		n("AIza", 35), n("dapi", 32), n("ghp_", 36), n("github_pat_", 82), n("glpat-", 20), n("xoxb-", 10), n("hf_", 34),
		n("ya29.", 20), n("npm_", 36), n("lin_api_", 40), "SG." + n("", 22) + "." + n("", 43), n("x-ak-", 20),
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln", "Bearer " + n("", 10), "basic dXNlcjpwYXNz",
		"-----BEGIN RSA PRIVATE KEY-----", `{"api_key": "abcdefgh"}`, "password=x", "db_password: hunter2",
		"/v1/items?access_token=abc", "https://h/?key=12345678", "postgres://u:p@h/db", "https://:p@h",
	} {
		if !secret.In(s) {
			t.Errorf("%q is taken for no credential", s)
		}
	}
	for _, s := range []string{
		"", "0193f1a2-7c1e-7d55-9b5e-0c1f1d3f8a77", "order-42", strings.Repeat("a", 256), "Zm9vYmFyYmF6cXV4Zm9vYmFyYmF6",
		"task-management-service-1", "risk-assessment-0123456789", "desk_live_" + n("", 24), "sk-short",
		"curl/8.5.0", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"Root=1-67891233-abcdef012345678912345678", "token-efficient-tools-2025-02-19", "max_tokens=100",
		"https://medium.com:443/@user", "http://localhost:3000/?page=2", "sentry-public_key=0123456789abcdef",
	} {
		if secret.In(s) {
			t.Errorf("%q is taken for a credential", s)
		}
	}
}
