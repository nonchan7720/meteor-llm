package responsesbridge

import (
	"crypto/rand"
	"fmt"
	"time"
)

// rbNewUUID returns a random (version 4) UUID, like Python's uuid.uuid4(). Tests replace it.
var rbNewUUID = func() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// rbNow is the clock behind created_at. Tests replace it.
var rbNow = time.Now
