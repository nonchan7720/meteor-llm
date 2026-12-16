package awsconfig

import (
	"io"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// HTTPClient is c for the AWS SDK. The SDK closes a request's body as soon as the response's
// headers arrive, and the body's WriteTo then fails with io.EOF; net/http may still be checking the
// body for bytes past its length then, through WriteTo when the body has one, and it closes the
// connection on that failure, breaking the response being read ("use of closed network
// connection"). Through c the body has no WriteTo, so the check reads it, and a closed body ends it
// cleanly.
func HTTPClient(c aws.HTTPClient) aws.HTTPClient {
	return sdkClient{c}
}

type sdkClient struct{ aws.HTTPClient }

func (c sdkClient) Do(r *http.Request) (*http.Response, error) {
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = readCloser{r.Body}
	}
	return c.HTTPClient.Do(r)
}

// readCloser hides every method of a body but Read and Close.
type readCloser struct{ io.ReadCloser }
