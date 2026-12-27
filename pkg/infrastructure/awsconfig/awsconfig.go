// Package awsconfig builds the AWS SDK v2 configuration of the AWS integrations (the Bedrock
// guardrail, the s3 callback) from LiteLLM-style settings: region, static keys, a shared profile,
// or a role to assume.
package awsconfig

import (
	"context"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go/middleware"
)

// Credentials select the region and the credentials. Empty fields fall back to the SDK's default
// chain (environment, shared config, instance role, ...).
type Credentials struct {
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	ProfileName     string
	// RoleName is the ARN of a role to assume with the credentials above.
	RoleName    string
	SessionName string
	ExternalID  string
}

// defaultRegion is LiteLLM's region when nothing names one.
const defaultRegion = "us-west-2"

// FromCredentials builds the AWS configuration. The region follows LiteLLM: the explicit region,
// else AWS_REGION_NAME, else AWS_REGION, else the shared configuration's (the profile's region,
// AWS_DEFAULT_REGION), else us-west-2. Its error, and those of a client made from it, quote no credential.
func FromCredentials(ctx context.Context, c Credentials) (aws.Config, error) {
	opts := []func(*config.LoadOptions) error{config.WithAPIOptions([]func(*middleware.Stack) error{maskAPICalls})}
	for _, v := range []string{c.Region, os.Getenv("AWS_REGION_NAME"), os.Getenv("AWS_REGION")} {
		if v != "" {
			opts = append(opts, config.WithRegion(v))
			break
		}
	}
	if c.ProfileName != "" {
		opts = append(opts, config.WithSharedConfigProfile(c.ProfileName))
	}
	if c.AccessKeyID != "" && c.SecretAccessKey != "" {
		opts = append(opts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, maskError(err)
	}
	if cfg.Region == "" {
		cfg.Region = defaultRegion
	}
	cfg.HTTPClient = HTTPClient(cfg.HTTPClient)
	if c.RoleName != "" {
		cfg.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), c.RoleName,
			func(o *stscreds.AssumeRoleOptions) {
				if c.SessionName != "" {
					o.RoleSessionName = c.SessionName
				}
				if c.ExternalID != "" {
					o.ExternalID = aws.String(c.ExternalID)
				}
			}))
	}
	cfg.Credentials = maskedCredentials{cfg.Credentials}
	return cfg, nil
}
