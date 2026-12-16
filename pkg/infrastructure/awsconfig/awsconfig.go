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

// Region follows LiteLLM: the explicit region, else AWS_REGION_NAME, else AWS_REGION, else
// us-west-2.
func Region(explicit string) string {
	for _, v := range []string{explicit, os.Getenv("AWS_REGION_NAME"), os.Getenv("AWS_REGION")} {
		if v != "" {
			return v
		}
	}
	return "us-west-2"
}

// FromCredentials builds the AWS configuration.
func FromCredentials(ctx context.Context, c Credentials) (aws.Config, error) {
	opts := []func(*config.LoadOptions) error{config.WithRegion(Region(c.Region))}
	if c.ProfileName != "" {
		opts = append(opts, config.WithSharedConfigProfile(c.ProfileName))
	}
	if c.AccessKeyID != "" && c.SecretAccessKey != "" {
		opts = append(opts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, err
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
	return cfg, nil
}
