package spendqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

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
				// grouped by session on every topic, deduplicated on a FIFO one
				wantDedup := map[bool]string{true: "batch-0"}[strings.HasSuffix(arn, ".fifo")]
				if aws.ToString(first.MessageGroupId) != "session-0" || aws.ToString(first.MessageDeduplicationId) != wantDedup {
					t.Errorf("group %v, deduplication %v", aws.ToString(first.MessageGroupId), aws.ToString(first.MessageDeduplicationId))
				}
			})
		}
	}
	if err := spendqueue.NewSNSWith(&fakeSNS{}, "arn", nil).Consume(t.Context(), nil); !errors.Is(err, spendqueue.ErrNoSubscription) {
		t.Errorf("consumed without a queue: %v", err)
	}
}

// TestSNSOnTheEmulator runs the SNS queue on the AWS emulator, consumed from a queue subscribed to
// its topic with raw message delivery and without.
func TestSNSOnTheEmulator(t *testing.T) {
	cfg, endpoint, client := awsEmulator(t)
	topics := sns.NewFromConfig(cfg, func(o *sns.Options) { o.BaseEndpoint = aws.String(endpoint) })
	for _, fifo := range []bool{false, true} {
		for _, failing := range []bool{false, true} {
			for _, rawDelivery := range []bool{false, true} {
				t.Run(fmt.Sprintf("fifo=%v/failing=%v/raw=%v", fifo, failing, rawDelivery), func(t *testing.T) {
					ctx := t.Context()
					url, queueARN := emulatedQueue(t, client, fifo)
					name, attrs := unique(t), map[string]string{}
					if fifo {
						name += ".fifo"
						attrs["FifoTopic"] = "true"
					}
					topic, err := topics.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String(name), Attributes: attrs})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						_, _ = topics.DeleteTopic(context.Background(), &sns.DeleteTopicInput{TopicArn: topic.TopicArn})
					})
					sub := &sns.SubscribeInput{TopicArn: topic.TopicArn, Protocol: aws.String("sqs"), Endpoint: aws.String(queueARN)}
					if rawDelivery {
						sub.Attributes = map[string]string{"RawMessageDelivery": "true"}
					}
					if _, err := topics.Subscribe(ctx, sub); err != nil {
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
						if _, err := topics.Publish(ctx, in); err != nil {
							t.Fatal(err)
						}
					}, failing)
				})
			}
		}
	}
}
