//go:build compat

package compat_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMasterKeyBoot starts both proxies with master keys that are not safe: they start, or refuse
// to, alike, and one that starts lets the same callers in.
func TestMasterKeyBoot(t *testing.T) {
	t.Parallel()
	bin, err := buildMeteor(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const permit = "  dangerously_permit_weak_or_unset_master_key: "
	// LiteLLM takes long to start: a few at a time
	slots := make(chan struct{}, 2)
	for name, tc := range map[string]struct {
		settings string
		env      []string
		starts   bool
	}{
		"no-key":                  {},
		"documented-key":          {settings: "  master_key: sk-1234\n"},
		"permitted-by-env":        {env: []string{"LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=TRUE"}, starts: true},
		"permitted-documented":    {settings: "  master_key: sk-1234\n" + permit + "true\n", starts: true},
		"permitted-by-env-ref":    {settings: permit + "os.environ/COMPAT_PERMIT\n", env: []string{"COMPAT_PERMIT=true"}, starts: true},
		"permitted-tagged":        {settings: permit + "!!bool \"true\"\n", starts: true},
		"permitted-merged":        {settings: "  <<: {dangerously_permit_weak_or_unset_master_key: true}\n", starts: true},
		"a-quoted-true-is-no-yes": {settings: permit + "\"true\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			src := "model_list:\n  - model_name: m\n    litellm_params: {model: openai/m, api_key: k, api_base: http://127.0.0.1:1}\n"
			if tc.settings != "" {
				src += "general_settings:\n" + tc.settings
			}
			if err := os.WriteFile(cfg, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			var got [2]string
			var wg sync.WaitGroup
			for i, command := range []func(ctx context.Context, port int) *exec.Cmd{
				func(ctx context.Context, port int) *exec.Cmd { return litellmBoot(ctx, cfg, tc.env, port) },
				func(ctx context.Context, port int) *exec.Cmd {
					cmd := exec.CommandContext(ctx, bin, "proxy", "-c", cfg, "--host", "127.0.0.1", "--port", fmt.Sprint(port))
					// LiteLLM's container does not get the master key settings of the test's environment either
					cmd.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool {
						return strings.HasPrefix(v, "LITELLM_MASTER_KEY=") || strings.HasPrefix(v, "LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=")
					}), tc.env...)
					return cmd
				},
			} {
				wg.Go(func() { got[i] = boot(t, command) })
			}
			wg.Wait()
			if got[0] != got[1] {
				t.Errorf("litellm: %s\nmeteor: %s", got[0], got[1])
			}
			if started := !strings.HasPrefix(got[0], "refused"); started != tc.starts {
				t.Errorf("litellm: %s, want it to start: %v", got[0], tc.starts)
			}
		})
	}
}

func litellmBoot(ctx context.Context, cfg string, env []string, port int) *exec.Cmd {
	image := os.Getenv("METEOR_COMPAT_LITELLM_IMAGE")
	if image == "" {
		image = defaultImage
	}
	name := fmt.Sprintf("meteor-compat-boot-%d-%d", os.Getpid(), port)
	args := []string{"run", "--rm", "--name", name, "--network", "host", "-e", "LITELLM_LOCAL_MODEL_COST_MAP=True", "-v", cfg + ":/app/config.yaml:ro"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	cmd := exec.CommandContext(ctx, "docker", append(args, image, "--config", "/app/config.yaml", "--host", "127.0.0.1", "--port", fmt.Sprint(port))...)
	cmd.Cancel = func() error { return exec.Command("docker", "rm", "-fv", name).Run() }
	return cmd
}

// boot starts a proxy and says that it refused to start, or the statuses /v1/models answers without
// a key, with a key that is not the master key and with LiteLLM's documented one.
func boot(t *testing.T, command func(ctx context.Context, port int) *exec.Cmd) string {
	port, err := freePort()
	if err != nil {
		t.Error(err)
		return "no port"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	var out strings.Builder
	cmd := command(ctx, port)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Error(err)
		return "not run"
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	for {
		select {
		case err := <-exited:
			if err != nil && strings.Contains(out.String(), "refused to start: ") {
				return "refused"
			}
			t.Errorf("the proxy ended: %v\n%s", err, out.String())
			return "ended"
		case <-time.After(200 * time.Millisecond):
		}
		if waitReady(url, time.Second) == nil {
			break
		}
	}
	var statuses []string
	for _, key := range []string{"", "Bearer sk-other", "Bearer sk-1234"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/v1/models", nil)
		if err != nil {
			t.Error(err)
			return "no request"
		}
		if key != "" {
			req.Header.Set("Authorization", key)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return "no answer"
		}
		_ = res.Body.Close()
		statuses = append(statuses, res.Status)
	}
	cancel()
	t.Logf("stopped: %v", <-exited)
	return "started: " + strings.Join(statuses, ", ")
}
