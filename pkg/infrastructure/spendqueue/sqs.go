package spendqueue

import (
	"context"
	"log/slog"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// sqsAPI is what the queue calls of SQS.
type sqsAPI interface {
	SendMessage(ctx context.Context, in *sqs.SendMessageInput, opts ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

// SQS is a queue on Amazon SQS: a batch is a message, deleted once written (a message not deleted
// is delivered again once its visibility timeout passes). A batch's message group is its session
// (else its ID): what a fair queue shares its deliveries out by, and a FIFO queue (.fifo) orders by;
// on a FIFO queue it is deduplicated by its ID. A message SNS delivered (not raw) is read from its
// envelope.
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
	// the group is the batch's session: a FIFO queue orders a session's batches and a fair queue
	// shares out its deliveries between the sessions
	in := &sqs.SendMessageInput{QueueUrl: aws.String(q.queueURL), MessageBody: aws.String(string(data)),
		MessageGroupId: aws.String(b.Group())}
	if fifo(q.queueURL) {
		in.MessageDeduplicationId = aws.String(b.ID)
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

func (q *SQS) Close() error { return nil }
