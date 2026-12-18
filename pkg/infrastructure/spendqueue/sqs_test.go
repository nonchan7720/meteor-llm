package spendqueue_test

import (
	"context"
	"encoding/json"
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
	"github.com/aws/aws-sdk-go-v2/service/sns"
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

// fakeSNS delivers what is published to its subscribed queue in SNS's envelope.
type fakeSNS struct {
	to *fakeSQS

	mu        sync.Mutex
	published []*sns.PublishInput
}

func (f *fakeSNS) Publish(ctx context.Context, in *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
	f.mu.Lock()
	f.published = append(f.published, in)
	f.mu.Unlock()
	env, _ := json.Marshal(map[string]string{
		"Type": "Notification", "MessageId": "m", "TopicArn": aws.ToString(in.TopicArn), "Message": aws.ToString(in.Message),
	})
	_, err := f.to.SendMessage(ctx, &sqs.SendMessageInput{MessageBody: aws.String(string(env)), MessageDeduplicationId: in.MessageDeduplicationId})
	return &sns.PublishOutput{}, err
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
				if fifo := strings.HasSuffix(url, ".fifo"); fifo != (first.MessageGroupId != nil) ||
					aws.ToString(first.MessageGroupId) != aws.ToString(first.MessageDeduplicationId) {
					t.Errorf("group %v, deduplication %v", first.MessageGroupId, first.MessageDeduplicationId)
				}
			})
		}
	}
}

func TestSNS(t *testing.T) {
	for _, arn := range []string{"arn:aws:sns:us-east-1:1:spends", "arn:aws:sns:us-east-1:1:spends.fifo"} {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failing=%v", arn[strings.LastIndex(arn, ":")+1:], failing), func(t *testing.T) {
				f := &fakeSNS{to: newFakeSQS()}
				newQueue := func() spend.Queue {
					return spendqueue.NewSNSWith(f, arn, spendqueue.NewSQSWith(f.to, "https://sqs.example/1/subscribed", quiet))
				}
				conformance(t, newQueue(), newQueue, func(data []byte) {
					_, _ = f.Publish(t.Context(), &sns.PublishInput{TopicArn: aws.String(arn), Message: aws.String(string(data))})
				}, failing)
				first := f.published[0]
				if aws.ToString(first.TopicArn) != arn {
					t.Errorf("published to %v", first.TopicArn)
				}
				if fifo := strings.HasSuffix(arn, ".fifo"); fifo != (first.MessageGroupId != nil) {
					t.Errorf("group %v", first.MessageGroupId)
				}
			})
		}
	}
	if err := spendqueue.NewSNSWith(&fakeSNS{}, "arn", nil).Consume(t.Context(), nil); !errors.Is(err, spendqueue.ErrNoSubscription) {
		t.Errorf("consumed without a queue: %v", err)
	}
}

// TestAWS runs the SQS and SNS queues on the AWS emulator METEOR_TEST_AWS_ENDPOINT names (MiniStack,
// see docker-compose.yml).
func TestAWS(t *testing.T) {
	endpoint := os.Getenv("METEOR_TEST_AWS_ENDPOINT")
	if endpoint == "" {
		t.Skip("METEOR_TEST_AWS_ENDPOINT is not set")
	}
	ctx := t.Context()
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")))
	if err != nil {
		t.Fatal(err)
	}
	sqsc := sqs.NewFromConfig(cfg, func(o *sqs.Options) { o.BaseEndpoint = aws.String(endpoint) })
	snsc := sns.NewFromConfig(cfg, func(o *sns.Options) { o.BaseEndpoint = aws.String(endpoint) })
	queue := func(t *testing.T, fifo bool) (url, arn string) {
		name, attrs := unique(t), map[string]string{"VisibilityTimeout": "1"}
		if fifo {
			name += ".fifo"
			attrs["FifoQueue"] = "true"
		}
		out, err := sqsc.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name), Attributes: attrs})
		if err != nil {
			t.Fatal(err)
		}
		url = aws.ToString(out.QueueUrl)
		t.Cleanup(func() { _, _ = sqsc.DeleteQueue(context.Background(), &sqs.DeleteQueueInput{QueueUrl: out.QueueUrl}) })
		a, err := sqsc.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
			QueueUrl: out.QueueUrl, AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
		})
		if err != nil {
			t.Fatal(err)
		}
		return url, a.Attributes[string(sqstypes.QueueAttributeNameQueueArn)]
	}
	for _, fifo := range []bool{false, true} {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("sqs/fifo=%v/failing=%v", fifo, failing), func(t *testing.T) {
				url, _ := queue(t, fifo)
				newQueue := func() spend.Queue { return spendqueue.NewSQS(cfg, url, endpoint, quiet) }
				conformance(t, newQueue(), newQueue, func(data []byte) {
					in := &sqs.SendMessageInput{QueueUrl: aws.String(url), MessageBody: aws.String(string(data))}
					if fifo {
						in.MessageGroupId, in.MessageDeduplicationId = aws.String("raw"), aws.String("raw")
					}
					if _, err := sqsc.SendMessage(ctx, in); err != nil {
						t.Fatal(err)
					}
				}, failing)
			})
			for _, rawDelivery := range []bool{false, true} {
				t.Run(fmt.Sprintf("sns/fifo=%v/failing=%v/raw=%v", fifo, failing, rawDelivery), func(t *testing.T) {
					url, queueARN := queue(t, fifo)
					name, attrs := unique(t), map[string]string{}
					if fifo {
						name += ".fifo"
						attrs["FifoTopic"] = "true"
					}
					topic, err := snsc.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String(name), Attributes: attrs})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _, _ = snsc.DeleteTopic(context.Background(), &sns.DeleteTopicInput{TopicArn: topic.TopicArn}) })
					sub := &sns.SubscribeInput{TopicArn: topic.TopicArn, Protocol: aws.String("sqs"), Endpoint: aws.String(queueARN)}
					if rawDelivery {
						sub.Attributes = map[string]string{"RawMessageDelivery": "true"}
					}
					if _, err := snsc.Subscribe(ctx, sub); err != nil {
						t.Fatal(err)
					}
					arn := aws.ToString(topic.TopicArn)
					newQueue := func() spend.Queue {
						return spendqueue.NewSNS(cfg, arn, endpoint, spendqueue.NewSQS(cfg, url, endpoint, quiet))
					}
					conformance(t, newQueue(), newQueue, func(data []byte) {
						in := &sns.PublishInput{TopicArn: topic.TopicArn, Message: aws.String(string(data))}
						if fifo {
							in.MessageGroupId, in.MessageDeduplicationId = aws.String("raw"), aws.String("raw")
						}
						if _, err := snsc.Publish(ctx, in); err != nil {
							t.Fatal(err)
						}
					}, failing)
				})
			}
		}
	}
}
