package spendqueue_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

// fakeSQS is a queue as SQS keeps one: a message received and not deleted is received again once
// its visibility timeout passes; on a FIFO queue a message whose deduplication ID was sent is not
// sent again.
type fakeSQS struct {
	visibility time.Duration

	mu      sync.Mutex
	msgs    []*fakeMessage
	dedup   map[string]bool
	sent    []*sqs.SendMessageInput
	handles int
}

type fakeMessage struct {
	body    string
	hidden  time.Time
	handle  string
	deleted bool
}

func newFakeSQS() *fakeSQS {
	return &fakeSQS{visibility: 100 * time.Millisecond, dedup: map[string]bool{}}
}

func (f *fakeSQS) SendMessage(_ context.Context, in *sqs.SendMessageInput, _ ...func(*sqs.Options)) (*sqs.SendMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, in)
	if id := aws.ToString(in.MessageDeduplicationId); id != "" {
		if f.dedup[id] {
			return &sqs.SendMessageOutput{}, nil
		}
		f.dedup[id] = true
	}
	f.msgs = append(f.msgs, &fakeMessage{body: aws.ToString(in.MessageBody)})
	return &sqs.SendMessageOutput{}, nil
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	now := time.Now()
	var out []sqstypes.Message
	for _, m := range f.msgs {
		if len(out) == int(in.MaxNumberOfMessages) {
			break
		}
		if m.deleted || now.Before(m.hidden) {
			continue
		}
		f.handles++
		m.hidden, m.handle = now.Add(f.visibility), fmt.Sprint(f.handles)
		out = append(out, sqstypes.Message{Body: aws.String(m.body), ReceiptHandle: aws.String(m.handle)})
	}
	f.mu.Unlock()
	if len(out) == 0 {
		// a long poll
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return &sqs.ReceiveMessageOutput{Messages: out}, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs {
		if m.handle == aws.ToString(in.ReceiptHandle) {
			m.deleted = true
			return &sqs.DeleteMessageOutput{}, nil
		}
	}
	return nil, errors.New("receipt handle is invalid")
}

func TestSQS(t *testing.T) {
	for _, url := range []string{"https://sqs.example/1/spends", "https://sqs.example/1/spends.fifo"} {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failing=%v", url[strings.LastIndex(url, "/")+1:], failing), func(t *testing.T) {
				f := newFakeSQS()
				newQueue := func() spend.Queue { return spendqueue.NewSQSWith(f, url, quiet) }
				conformance(t, newQueue(), newQueue, func(data []byte) {
					_, _ = f.SendMessage(t.Context(), &sqs.SendMessageInput{MessageBody: aws.String(string(data))})
				}, failing)
				first := f.sent[0]
				if aws.ToString(first.QueueUrl) != url {
					t.Errorf("sent to %v", first.QueueUrl)
				}
				// grouped by session on every queue (a fair queue's tenant), deduplicated on a FIFO one
				wantDedup := map[bool]string{true: "batch-0"}[strings.HasSuffix(url, ".fifo")]
				if aws.ToString(first.MessageGroupId) != "session-0" || aws.ToString(first.MessageDeduplicationId) != wantDedup {
					t.Errorf("group %v, deduplication %v", aws.ToString(first.MessageGroupId), aws.ToString(first.MessageDeduplicationId))
				}
			})
		}
	}
}

// awsEmulator is the AWS emulator METEOR_TEST_AWS_ENDPOINT names (MiniStack, see
// docker-compose.yml): its configuration and endpoint, and its SQS client.
func awsEmulator(t *testing.T) (aws.Config, string, *sqs.Client) {
	endpoint := os.Getenv("METEOR_TEST_AWS_ENDPOINT")
	if endpoint == "" {
		t.Skip("METEOR_TEST_AWS_ENDPOINT is not set")
	}
	cfg, err := awsconfig.LoadDefaultConfig(t.Context(), awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")))
	if err != nil {
		t.Fatal(err)
	}
	return cfg, endpoint, sqs.NewFromConfig(cfg, func(o *sqs.Options) { o.BaseEndpoint = aws.String(endpoint) })
}

// emulatedQueue makes a queue (FIFO or not) whose messages are delivered again a second after they
// are received, and returns its URL and ARN.
func emulatedQueue(t *testing.T, client *sqs.Client, fifo bool) (url, arn string) {
	ctx := t.Context()
	name, attrs := unique(t), map[string]string{"VisibilityTimeout": "1"}
	if fifo {
		name += ".fifo"
		attrs["FifoQueue"] = "true"
	}
	out, err := client.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name), Attributes: attrs})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = client.DeleteQueue(context.Background(), &sqs.DeleteQueueInput{QueueUrl: out.QueueUrl}) })
	a, err := client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: out.QueueUrl, AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	if err != nil {
		t.Fatal(err)
	}
	return aws.ToString(out.QueueUrl), a.Attributes[string(sqstypes.QueueAttributeNameQueueArn)]
}

// TestSQSOnTheEmulator runs the SQS queue on the AWS emulator.
func TestSQSOnTheEmulator(t *testing.T) {
	cfg, endpoint, client := awsEmulator(t)
	for _, fifo := range []bool{false, true} {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("fifo=%v/failing=%v", fifo, failing), func(t *testing.T) {
				url, _ := emulatedQueue(t, client, fifo)
				newQueue := func() spend.Queue { return spendqueue.NewSQS(cfg, url, endpoint, quiet) }
				conformance(t, newQueue(), newQueue, func(data []byte) {
					in := &sqs.SendMessageInput{QueueUrl: aws.String(url), MessageBody: aws.String(string(data))}
					if fifo {
						in.MessageGroupId, in.MessageDeduplicationId = aws.String("raw"), aws.String("raw")
					}
					if _, err := client.SendMessage(t.Context(), in); err != nil {
						t.Fatal(err)
					}
				}, failing)
			})
		}
	}
}
