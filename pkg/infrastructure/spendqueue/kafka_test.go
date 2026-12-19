package spendqueue_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

// kafkaBrokers are kfake's, and the Kafka METEOR_TEST_KAFKA_BROKERS names (comma separated).
func kafkaBrokers(t *testing.T, topic string) map[string][]string {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, topic))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	brokers := map[string][]string{"kfake": c.ListenAddrs()}
	if b := os.Getenv("METEOR_TEST_KAFKA_BROKERS"); b != "" {
		brokers["kafka"] = strings.Split(b, ",")
	}
	return brokers
}

func TestKafka(t *testing.T) {
	spendqueue.RetryAfter(t, 50*time.Millisecond)
	for _, failing := range []bool{false, true} {
		topic := unique(t)
		for name, brokers := range kafkaBrokers(t, topic) {
			t.Run(fmt.Sprintf("%s/failing=%v", name, failing), func(t *testing.T) {
				newQueue := func() spend.Queue {
					q, err := spendqueue.NewKafka(spendqueue.KafkaOptions{Brokers: brokers, Topic: topic, Group: topic, Logger: quiet})
					if err != nil {
						t.Fatal(err)
					}
					return q
				}
				pub := newQueue()
				defer func() { _ = pub.Close() }()
				raw, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.DefaultProduceTopic(topic), kgo.AllowAutoTopicCreation())
				if err != nil {
					t.Fatal(err)
				}
				defer raw.Close()
				conformance(t, pub, newQueue, func(data []byte) {
					if err := raw.ProduceSync(t.Context(), &kgo.Record{Value: data}).FirstErr(); err != nil {
						t.Fatal(err)
					}
				}, failing)
			})
		}
	}
}

func TestKafkaOptions(t *testing.T) {
	if _, err := spendqueue.NewKafka(spendqueue.KafkaOptions{}); err == nil {
		t.Error("no brokers: no error")
	}
	for _, m := range []string{"plain", "SCRAM-SHA-256", "scram-sha-512"} {
		if _, err := spendqueue.NewKafka(spendqueue.KafkaOptions{Brokers: []string{"b:9092"}, SASLMechanism: m}); err != nil {
			t.Errorf("%s: %v", m, err)
		}
	}
	if _, err := spendqueue.NewKafka(spendqueue.KafkaOptions{Brokers: []string{"b:9092"}, SASLMechanism: "GSSAPI"}); err == nil {
		t.Error("GSSAPI: no error")
	}
}

// A batch's record is keyed by its session (a session's batches go to one partition), else by its ID.
func TestKafkaKeysBySession(t *testing.T) {
	topic := unique(t)
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, topic))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	q, err := spendqueue.NewKafka(spendqueue.KafkaOptions{Brokers: c.ListenAddrs(), Topic: topic, Group: topic, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	at := time.Now()
	for _, b := range []spend.Batch{spend.NewBatch("b1", at, "s1", nil), spend.NewBatch("b2", at, "", nil)} {
		if err := q.Publish(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	read, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	keys := map[string]string{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for len(keys) < 2 && ctx.Err() == nil {
		read.PollFetches(ctx).EachRecord(func(r *kgo.Record) {
			b, err := spend.DecodeBatch(r.Value)
			if err != nil {
				t.Fatal(err)
			}
			keys[b.ID] = string(r.Key)
		})
	}
	if keys["b1"] != "s1" || keys["b2"] != "b2" {
		t.Errorf("keys %v", keys)
	}
}
