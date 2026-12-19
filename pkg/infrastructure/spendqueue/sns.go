package spendqueue

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// snsAPI is what the queue calls of SNS.
type snsAPI interface {
	Publish(ctx context.Context, in *sns.PublishInput, opts ...func(*sns.Options)) (*sns.PublishOutput, error)
}

// SNS is a queue that publishes to an Amazon SNS topic, and consumes from an SQS queue subscribed to
// it (raw message delivery or not). A batch's message group is its session (else its ID), which a
// standard topic hands to the fair queues subscribed to it and a FIFO topic (.fifo) orders by; on a
// FIFO topic it is deduplicated by its ID.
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
	in := &sns.PublishInput{TopicArn: aws.String(q.topicARN), Message: aws.String(string(data)),
		MessageGroupId: aws.String(b.Group())}
	if fifo(q.topicARN) {
		in.MessageDeduplicationId = aws.String(b.ID)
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
