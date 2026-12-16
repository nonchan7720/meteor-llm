package awsconfig_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
)

func TestRegion(t *testing.T) {
	t.Setenv("AWS_REGION_NAME", "")
	t.Setenv("AWS_REGION", "")
	if got := awsconfig.Region(""); got != "us-west-2" {
		t.Errorf("default: %s", got)
	}
	t.Setenv("AWS_REGION", "eu-west-1")
	if got := awsconfig.Region(""); got != "eu-west-1" {
		t.Errorf("AWS_REGION: %s", got)
	}
	t.Setenv("AWS_REGION_NAME", "ap-northeast-1")
	if got := awsconfig.Region(""); got != "ap-northeast-1" {
		t.Errorf("AWS_REGION_NAME: %s", got)
	}
	if got := awsconfig.Region("us-east-1"); got != "us-east-1" {
		t.Errorf("explicit: %s", got)
	}
}

func TestLoadStatic(t *testing.T) {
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
