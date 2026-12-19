package awsconfig_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
)

func TestRegion(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "config")
	if err := os.WriteFile(shared, []byte("[default]\nregion = sa-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "none"))
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_REGION_NAME", "")
	t.Setenv("AWS_REGION", "")
	region := func(explicit string) string {
		t.Helper()
		cfg, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: explicit})
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Region
	}
	if got := region(""); got != "us-west-2" {
		t.Errorf("default: %s", got)
	}
	t.Setenv("AWS_CONFIG_FILE", shared)
	if got := region(""); got != "sa-east-1" {
		t.Errorf("shared config: %s", got)
	}
	t.Setenv("AWS_REGION", "eu-west-1")
	if got := region(""); got != "eu-west-1" {
		t.Errorf("AWS_REGION: %s", got)
	}
	t.Setenv("AWS_REGION_NAME", "ap-northeast-1")
	if got := region(""); got != "ap-northeast-1" {
		t.Errorf("AWS_REGION_NAME: %s", got)
	}
	if got := region("us-east-1"); got != "us-east-1" {
		t.Errorf("explicit: %s", got)
	}
}

func TestLoadStatic(t *testing.T) {
	t.Parallel()
	cfg, err := awsconfig.FromCredentials(t.Context(), awsconfig.Credentials{Region: "us-east-1", AccessKeyID: "AK", SecretAccessKey: "SK", SessionToken: "ST"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Region != "us-east-1" {
		t.Errorf("region: %s", cfg.Region)
	}
	c, err := cfg.Credentials.Retrieve(t.Context())
	if err != nil || c.AccessKeyID != "AK" || c.SecretAccessKey != "SK" || c.SessionToken != "ST" {
		t.Errorf("credentials: %+v %v", c, err)
	}
}
