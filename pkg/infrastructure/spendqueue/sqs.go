package spendqueue

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// sqsAPI is what the queue calls of SQS.
type sqsAPI interface {
	SendMessage(ctx context.Context, in *sqs.SendMessageInput, opts ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

// snsAPI is what the queue calls of SNS.
type snsAPI interface {
	Publish(ctx context.Context, in *sns.PublishInput, opts ...func(*sns.Options)) (*sns.PublishOutput, error)
}

// SQS is a queue on Amazon SQS: a batch is a message, deleted once written (a message not deleted
// is delivered again once its visibility timeout passes). On a FIFO queue (.fifo) a batch is its own
// message group, deduplicated by its ID. A message SNS delivered (not raw) is read from its envelope.
type SQS struct {
	client   sqsAPI
	queueURL string
	logger   *slog.Logger
}

var _ spend.Queue = (*SQS)(nil)

// NewSQS returns the queue at queueURL; cfg reaches AWS (an endpoint override reaches an emulator).
func NewSQS(cfg aws.Config, queueURL, endpoint string, logger *slog.Logger) *SQS {
	client := sqs.NewFromConfig(cfg, func(o *sqs.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
	return newSQS(client, queueURL, logger)
}

func newSQS(client sqsAPI, queueURL string, logger *slog.Logger) *SQS {
	if logger == nil {
		logger = slog.Default()
	}
	return &SQS{client: client, queueURL: queueURL, logger: logger}
}

func fifo(name string) bool { return strings.HasSuffix(name, ".fifo") }

func (q *SQS) Publish(ctx context.Context, b spend.Batch) error {
	data, err := b.Encode()
	if err != nil {
		return err
	}
	in := &sqs.SendMessageInput{QueueUrl: aws.String(q.queueURL), MessageBody: aws.String(string(data))}
	if fifo(q.queueURL) {
		in.MessageGroupId, in.MessageDeduplicationId = aws.String(b.ID), aws.String(b.ID)
	}
	_, err = q.client.SendMessage(ctx, in)
	return err
}

// sqsWait is how long a receive waits for a message (SQS's longest long poll).
const sqsWait = 20

func (q *SQS) Consume(ctx context.Context, handle func(context.Context, spend.Batch) error) error {
	for ctx.Err() == nil {
		out, err := q.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: aws.String(q.queueURL), MaxNumberOfMessages: 10, WaitTimeSeconds: sqsWait,
		})
		if err != nil {
			if ctx.Err() == nil {
				q.logger.ErrorContext(ctx, "spend queue: receiving from SQS failed", "error", err)
				sleep(ctx, retryWait)
			}
			continue
		}
		for _, m := range out.Messages {
			if !deliver(ctx, q.logger, unwrapSNS([]byte(aws.ToString(m.Body))), handle) {
				// delivered again once its visibility timeout passes
				continue
			}
			if _, err := q.client.DeleteMessage(context.WithoutCancel(ctx), &sqs.DeleteMessageInput{
				QueueUrl: aws.String(q.queueURL), ReceiptHandle: m.ReceiptHandle,
			}); err != nil {
				q.logger.ErrorContext(ctx, "spend queue: deleting an SQS message failed; it will be delivered again", "error", err)
			}
		}
	}
	return nil
}

// unwrapSNS is the message of an SNS notification's envelope; any other body as it is.
func unwrapSNS(body []byte) []byte {
	var env struct {
		Type     string `json:"Type"`
		Message  string `json:"Message"`
		TopicArn string `json:"TopicArn"`
	}
	if json.Unmarshal(body, &env) == nil && env.Type == "Notification" && env.TopicArn != "" {
		return []byte(env.Message)
	}
	return body
}

func (q *SQS) Close() error { return nil }

// SNS is a queue that publishes to an Amazon SNS topic, and consumes from an SQS queue subscribed to
// it (raw message delivery or not). On a FIFO topic (.fifo) a batch is its own message group,
// deduplicated by its ID.
type SNS struct {
	client   snsAPI
	topicARN string
	// from is the queue subscribed to the topic; nil when this process only publishes
	from *SQS
}

var _ spend.Queue = (*SNS)(nil)

// NewSNS returns the queue of the topic; from is the SQS queue its batches are consumed from (nil
// for none).
func NewSNS(cfg aws.Config, topicARN, endpoint string, from *SQS) *SNS {
	client := sns.NewFromConfig(cfg, func(o *sns.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})
	return newSNS(client, topicARN, from)
}

func newSNS(client snsAPI, topicARN string, from *SQS) *SNS {
	return &SNS{client: client, topicARN: topicARN, from: from}
}

func (q *SNS) Publish(ctx context.Context, b spend.Batch) error {
	data, err := b.Encode()
	if err != nil {
		return err
	}
	in := &sns.PublishInput{TopicArn: aws.String(q.topicARN), Message: aws.String(string(data))}
	if fifo(q.topicARN) {
		in.MessageGroupId, in.MessageDeduplicationId = aws.String(b.ID), aws.String(b.ID)
	}
	_, err = q.client.Publish(ctx, in)
	return err
}

// ErrNoSubscription is the consumption of an SNS topic without the SQS queue subscribed to it.
var ErrNoSubscription = errors.New("spend queue: SNS is consumed from an SQS queue subscribed to the topic; none is set")

func (q *SNS) Consume(ctx context.Context, handle func(context.Context, spend.Batch) error) error {
	if q.from == nil {
		return ErrNoSubscription
	}
	return q.from.Consume(ctx, handle)
}

func (q *SNS) Close() error { return nil }
