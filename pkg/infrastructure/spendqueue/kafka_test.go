package spendqueue_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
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

// A batch that fails holds back its partition only: the others are written meanwhile, and the
// partition goes on, in order, once the batch is written.
func TestKafkaHoldsBackAFailingPartitionOnly(t *testing.T) {
	spendqueue.RetryAfter(t, 20*time.Millisecond)
	topic := unique(t)
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, topic))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.DefaultProduceTopic(topic),
		kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	produce := func(id string, partition int32) {
		data, err := spend.NewBatch(id, time.Now(), "", nil).Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := raw.ProduceSync(t.Context(), &kgo.Record{Value: data, Partition: partition}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	produce("stuck", 0)
	produce("after-stuck", 0)
	produce("p1", 1)
	produce("p2", 2)

	q, err := spendqueue.NewKafka(spendqueue.KafkaOptions{Brokers: c.ListenAddrs(), Topic: topic, Group: topic, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	var mu sync.Mutex
	var written []string
	failing := true
	has := func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(written, id)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		done <- q.Consume(ctx, func(_ context.Context, b spend.Batch) error {
			mu.Lock()
			defer mu.Unlock()
			if b.ID == "stuck" && failing {
				return errors.New("down")
			}
			written = append(written, b.ID)
			return nil
		})
	}()
	wait := func(ids ...string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for slices.ContainsFunc(ids, func(id string) bool { return !has(id) }) {
			if time.Now().After(deadline) {
				mu.Lock()
				defer mu.Unlock()
				t.Fatalf("written %v, waiting for %v", written, ids)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait("p1", "p2")
	if has("after-stuck") {
		t.Fatal("a batch was written before the one ahead of it in its partition")
	}
	mu.Lock()
	failing = false
	mu.Unlock()
	wait("stuck", "after-stuck")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if i, j := slices.Index(written, "stuck"), slices.Index(written, "after-stuck"); i > j {
		t.Errorf("written out of order: %v", written)
	}
}
