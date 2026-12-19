package spendqueue

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// KafkaOptions are a Kafka topic's.
type KafkaOptions struct {
	Brokers []string
	// Topic is the topic (DefaultName); Group the consumer group (DefaultGroup).
	Topic, Group string
	// SASLMechanism is PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512 (none when empty), with SASLUsername and
	// SASLPassword.
	SASLMechanism, SASLUsername, SASLPassword string
	// TLS connects over TLS.
	TLS    bool
	Logger *slog.Logger
}

// Kafka is a queue on a Kafka topic: a batch is a record keyed by its group (its session, else its
// ID: a session's batches go to one partition), read by a consumer group whose offsets are committed
// once the batches are written.
type Kafka struct {
	o    KafkaOptions
	base []kgo.Opt

	mu       sync.Mutex
	producer *kgo.Client
}

var _ spend.Queue = (*Kafka)(nil)

// NewKafka returns the queue of o. It does not connect until it is used.
func NewKafka(o KafkaOptions) (*Kafka, error) {
	if len(o.Brokers) == 0 {
		return nil, fmt.Errorf("kafka: no brokers")
	}
	if o.Topic == "" {
		o.Topic = DefaultName
	}
	if o.Group == "" {
		o.Group = DefaultGroup
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	base := []kgo.Opt{kgo.SeedBrokers(o.Brokers...)}
	if o.TLS {
		base = append(base, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if o.SASLMechanism != "" {
		m, err := saslMechanism(o)
		if err != nil {
			return nil, err
		}
		base = append(base, kgo.SASL(m))
	}
	return &Kafka{o: o, base: base}, nil
}

func saslMechanism(o KafkaOptions) (sasl.Mechanism, error) {
	switch strings.ToUpper(o.SASLMechanism) {
	case "PLAIN":
		return plain.Auth{User: o.SASLUsername, Pass: o.SASLPassword}.AsMechanism(), nil
	case "SCRAM-SHA-256":
		return scram.Auth{User: o.SASLUsername, Pass: o.SASLPassword}.AsSha256Mechanism(), nil
	case "SCRAM-SHA-512":
		return scram.Auth{User: o.SASLUsername, Pass: o.SASLPassword}.AsSha512Mechanism(), nil
	}
	return nil, fmt.Errorf("kafka: sasl_mechanism %q: not PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512", o.SASLMechanism)
}

func (k *Kafka) client() (*kgo.Client, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.producer != nil {
		return k.producer, nil
	}
	cl, err := kgo.NewClient(append(k.base, kgo.DefaultProduceTopic(k.o.Topic), kgo.AllowAutoTopicCreation(),
		kgo.RequiredAcks(kgo.AllISRAcks()))...)
	if err != nil {
		return nil, err
	}
	k.producer = cl
	return cl, nil
}

func (k *Kafka) Publish(ctx context.Context, b spend.Batch) error {
	data, err := b.Encode()
	if err != nil {
		return err
	}
	cl, err := k.client()
	if err != nil {
		return err
	}
	return cl.ProduceSync(ctx, &kgo.Record{Key: []byte(b.Group()), Value: data}).FirstErr()
}

func (k *Kafka) Consume(ctx context.Context, handle func(context.Context, spend.Batch) error) error {
	cl, err := kgo.NewClient(append(k.base, kgo.ConsumerGroup(k.o.Group), kgo.ConsumeTopics(k.o.Topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.DisableAutoCommit(), kgo.AllowAutoTopicCreation())...)
	if err != nil {
		return err
	}
	defer cl.Close()
	log := k.o.Logger
	for ctx.Err() == nil {
		fetches := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			break
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			log.ErrorContext(ctx, "spend queue: reading Kafka failed", "topic", topic, "partition", partition, "error", err)
		})
		var done []*kgo.Record
		stopped := false
		fetches.EachRecord(func(r *kgo.Record) {
			// a partition's records are written in order: a batch that fails is tried again before the
			// next, and once stopping none after it is committed (a commit covers what comes before)
			if stopped {
				return
			}
			for !deliver(ctx, log, r.Value, handle) {
				if !sleep(ctx, retryWait) {
					stopped = true
					return
				}
			}
			done = append(done, r)
		})
		if len(done) > 0 {
			if err := cl.CommitRecords(context.WithoutCancel(ctx), done...); err != nil {
				log.ErrorContext(ctx, "spend queue: committing Kafka offsets failed; the batches will be delivered again", "error", err)
			}
		}
		if errs := fetches.Errors(); len(errs) > 0 && len(done) == 0 {
			sleep(ctx, retryWait)
		}
	}
	return nil
}

func (k *Kafka) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.producer != nil {
		k.producer.Close()
		k.producer = nil
	}
	return nil
}
