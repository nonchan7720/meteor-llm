package factory

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

// SpendQueue builds the queue of general_settings.cost_queue (q, validated by config.Load).
func SpendQueue(ctx context.Context, q *config.CostQueue, logger *slog.Logger) (spend.Queue, error) {
	switch q.Type {
	case config.CostQueueRedis:
		return spendqueue.NewRedis(spendqueue.RedisOptions{URL: q.RedisURL, Stream: q.Stream, Group: q.Group, Logger: logger})
	case config.CostQueueSQS:
		cfg, err := awsconfig.FromCredentials(ctx, awsconfig.Credentials{
			Region: q.AWSRegionName, AccessKeyID: q.AWSAccessKeyID, SecretAccessKey: q.AWSSecretAccessKey,
			SessionToken: q.AWSSessionToken, ProfileName: q.AWSProfileName, RoleName: q.AWSRoleName,
			SessionName: q.AWSSessionName, ExternalID: q.AWSExternalID,
		})
		if err != nil {
			return nil, fmt.Errorf("cost_queue: %w", err)
		}
		if q.QueueURL == "" {
			return nil, fmt.Errorf("cost_queue: type sqs needs queue_url")
		}
		return spendqueue.NewSQS(cfg, q.QueueURL, q.EndpointURL, logger), nil
	}
	return nil, fmt.Errorf("cost_queue: type %q: not one of %s", q.Type, strings.Join(config.CostQueueTypes, ", "))
}
