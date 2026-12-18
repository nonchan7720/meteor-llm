package factory_test

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

func TestSpendQueue(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	for _, c := range []struct {
		q    config.CostQueue
		want string
	}{
		{config.CostQueue{Type: "redis", RedisURL: "redis://127.0.0.1:1"}, "*spendqueue.Redis"},
		{config.CostQueue{Type: "kafka", Brokers: config.StringList{"127.0.0.1:1"}, SASLMechanism: "PLAIN"}, "*spendqueue.Kafka"},
		{config.CostQueue{Type: "sqs", QueueURL: "https://sqs/1/q", AWSRegionName: "us-east-1", AWSAccessKeyID: "a", AWSSecretAccessKey: "s"}, "*spendqueue.SQS"},
		{config.CostQueue{Type: "sns", TopicARN: "arn:t", AWSRegionName: "us-east-1"}, "*spendqueue.SNS"},
	} {
		q, err := factory.SpendQueue(t.Context(), &c.q, logger)
		if err != nil {
			t.Fatalf("%s: %v", c.q.Type, err)
		}
		if got := fmt.Sprintf("%T", q); got != c.want {
			t.Errorf("%s: %s", c.q.Type, got)
		}
		_ = q.Close()
	}
	// an SNS topic consumed without its queue says so
	q, _ := factory.SpendQueue(t.Context(), &config.CostQueue{Type: "sns", TopicARN: "arn:t", AWSRegionName: "us-east-1"}, logger)
	if err := q.Consume(t.Context(), nil); err != spendqueue.ErrNoSubscription {
		t.Errorf("consumed: %v", err)
	}
	if _, err := factory.SpendQueue(t.Context(), &config.CostQueue{Type: "kafka", Brokers: config.StringList{"b"}, SASLMechanism: "x"}, logger); err == nil {
		t.Error("an unknown SASL mechanism was accepted")
	}
	if _, err := factory.SpendQueue(t.Context(), &config.CostQueue{Type: "nats"}, logger); err == nil {
		t.Error("an unknown type was accepted")
	}
}
