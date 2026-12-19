package spendqueue

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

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
	c := &kafkaConsumer{log: k.o.Logger, handle: handle, waiting: map[topicPartition]*waitingPartition{}}
	cl, err := kgo.NewClient(append(k.base, kgo.ConsumerGroup(k.o.Group), kgo.ConsumeTopics(k.o.Topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.DisableAutoCommit(), kgo.AllowAutoTopicCreation(),
		kgo.OnPartitionsRevoked(c.drop), kgo.OnPartitionsLost(c.drop))...)
	if err != nil {
		return err
	}
	defer cl.Close()
	c.cl = cl
	for ctx.Err() == nil {
		c.retry(ctx)
		// while a partition waits, the poll returns in time to try it again
		poll, cancel := ctx, context.CancelFunc(func() {})
		if c.anyWaiting() {
			poll, cancel = context.WithTimeout(ctx, retryWait)
		}
		fetches := cl.PollFetches(poll)
		cancel()
		if ctx.Err() != nil {
			break
		}
		failed := false
		fetches.EachError(func(topic string, partition int32, err error) {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return
			}
			failed = true
			c.log.ErrorContext(ctx, "spend queue: reading Kafka failed", "topic", topic, "partition", partition, "error", err)
		})
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			c.take(ctx, topicPartition{p.Topic, p.Partition}, p.Records)
		})
		c.commit(ctx)
		if failed && fetches.NumRecords() == 0 {
			sleep(ctx, retryWait)
		}
	}
	return nil
}

type topicPartition struct {
	topic     string
	partition int32
}

// waitingPartition is a partition paused on a batch that failed: its records from that batch on, to
// write again at next.
type waitingPartition struct {
	records []*kgo.Record
	next    time.Time
}

// kafkaConsumer writes the records of the partitions assigned to it, each in order. A batch that
// fails pauses its partition only, which is tried again after retryWait while the others go on;
// only what was written is committed (a commit covers what comes before it in its partition).
type kafkaConsumer struct {
	cl     *kgo.Client
	log    *slog.Logger
	handle func(context.Context, spend.Batch) error

	mu      sync.Mutex
	waiting map[topicPartition]*waitingPartition
	// done are the records written since the last commit
	done []*kgo.Record
}

// take writes the records a fetch returned of a partition, in order, up to one that fails, which
// pauses the partition. Records of a partition already paused (fetched before it was) wait behind it.
func (c *kafkaConsumer) take(ctx context.Context, tp topicPartition, records []*kgo.Record) {
	c.mu.Lock()
	w := c.waiting[tp]
	if w != nil {
		w.records = append(w.records, records...)
	}
	c.mu.Unlock()
	if w == nil {
		c.write(ctx, tp, records)
	}
}

// write writes the records of tp in order; from one that fails on, they wait, and tp is paused.
func (c *kafkaConsumer) write(ctx context.Context, tp topicPartition, records []*kgo.Record) {
	for i, r := range records {
		if !deliver(ctx, c.log, r.Value, c.handle) {
			c.mu.Lock()
			c.waiting[tp] = &waitingPartition{records: records[i:], next: time.Now().Add(retryWait)}
			c.mu.Unlock()
			c.cl.PauseFetchPartitions(map[string][]int32{tp.topic: {tp.partition}})
			return
		}
		c.mu.Lock()
		c.done = append(c.done, r)
		c.mu.Unlock()
	}
	c.mu.Lock()
	delete(c.waiting, tp)
	c.mu.Unlock()
}

// retry writes again the partitions whose wait is over, resuming those it wrote all of.
func (c *kafkaConsumer) retry(ctx context.Context) {
	now := time.Now()
	c.mu.Lock()
	due := map[topicPartition][]*kgo.Record{}
	for tp, w := range c.waiting {
		if !now.Before(w.next) {
			due[tp] = w.records
			delete(c.waiting, tp)
		}
	}
	c.mu.Unlock()
	for tp, records := range due {
		c.write(ctx, tp, records)
		c.mu.Lock()
		_, still := c.waiting[tp]
		c.mu.Unlock()
		if !still {
			c.cl.ResumeFetchPartitions(map[string][]int32{tp.topic: {tp.partition}})
		}
	}
	c.commit(ctx)
}

func (c *kafkaConsumer) anyWaiting() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiting) > 0
}

// commit commits the records written.
func (c *kafkaConsumer) commit(ctx context.Context) {
	c.mu.Lock()
	done := c.done
	c.done = nil
	c.mu.Unlock()
	if len(done) == 0 {
		return
	}
	if err := c.cl.CommitRecords(context.WithoutCancel(ctx), done...); err != nil {
		c.log.ErrorContext(ctx, "spend queue: committing Kafka offsets failed; the batches will be delivered again", "error", err)
	}
}

// drop forgets what waits of the partitions taken from the consumer: whoever is assigned them reads
// them again from their last commit.
func (c *kafkaConsumer) drop(_ context.Context, cl *kgo.Client, gone map[string][]int32) {
	c.mu.Lock()
	for topic, partitions := range gone {
		for _, p := range partitions {
			delete(c.waiting, topicPartition{topic, p})
		}
	}
	c.mu.Unlock()
	cl.ResumeFetchPartitions(gone)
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
