package factory_test

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/factory"
)

func TestSpendQueue(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	for _, c := range []struct {
		q    config.CostQueue
		want string
	}{
		{config.CostQueue{Type: "redis", RedisURL: "redis://127.0.0.1:1"}, "*spendqueue.Redis"},
		{config.CostQueue{Type: "sqs", QueueURL: "https://sqs/1/q", AWSRegionName: "us-east-1", AWSAccessKeyID: "a", AWSSecretAccessKey: "s"}, "*spendqueue.SQS"},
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
	if _, err := factory.SpendQueue(t.Context(), &config.CostQueue{Type: "nats"}, logger); err == nil {
		t.Error("an unknown type was accepted")
	}
}
