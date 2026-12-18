package spendqueue

import (
	"testing"
	"time"
)

type (
	SQSAPI = sqsAPI
	SNSAPI = snsAPI
)

var (
	NewSQSWith = newSQS
	NewSNSWith = newSNS
)

// RetryAfter makes consumers read again after d once their queue failed, for t.
func RetryAfter(t testing.TB, d time.Duration) {
	was := retryWait
	retryWait = d
	t.Cleanup(func() { retryWait = was })
}
