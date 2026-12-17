package upstream

import (
	"context"
	"maps"
	"net/http"
	"strings"

	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// sigV4Computed are the headers SigV4 computes: a deployment's extra_headers do not set them
// (LiteLLM's SIGV4_COMPUTED_HEADERS), but an Authorization that is not SigV4's own.
var sigV4Computed = map[string]bool{"authorization": true, "x-amz-date": true, "x-amz-security-token": true, "date": true}

// awsSignedHeader is whether LiteLLM signs a header it sends Bedrock (_filter_headers_for_aws_signature):
// AWS's own headers are signed, others are added after signing.
func awsSignedHeader(name string) bool {
	switch name = strings.ToLower(name); name {
	case "host", "content-type", "date", "x-amz-date", "x-amz-security-token", "x-amz-content-sha256":
		return true
	}
	return strings.HasPrefix(name, "x-amz-") || strings.HasPrefix(name, "x-amzn-")
}

// extraHeaders splits a deployment's extra_headers as LiteLLM sends them to Bedrock: those signed
// with the request, and those set after signing. With SigV4, an Authorization of the extra_headers
// that is not SigV4's replaces the signature; with a Bedrock API key the bearer token stays.
func extraHeaders(extra map[string]string, bearer bool) (signed, after http.Header) {
	signed, after = http.Header{}, http.Header{}
	for k, v := range extra {
		lower := strings.ToLower(k)
		switch {
		case lower == "authorization":
			if !bearer && !strings.HasPrefix(v, "AWS4-HMAC-SHA256") {
				after.Set(k, v)
			}
		case sigV4Computed[lower]:
		case bearer:
			after.Set(k, v)
		case awsSignedHeader(lower):
			signed.Set(k, v)
		default:
			after.Set(k, v)
		}
	}
	return signed, after
}

// sendExtraHeaders is the SDK option that sends a deployment's extra_headers (extraHeaders).
func sendExtraHeaders(extra map[string]string, bearer bool) func(*middleware.Stack) error {
	signed, after := extraHeaders(extra, bearer)
	set := func(h http.Header) func(*smithyhttp.Request) {
		return func(r *smithyhttp.Request) { maps.Copy(r.Header, h) }
	}
	return func(stack *middleware.Stack) error {
		if len(signed) > 0 {
			if err := stack.Build.Add(middleware.BuildMiddlewareFunc("meteorSignedExtraHeaders",
				func(ctx context.Context, in middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
					if r, ok := in.Request.(*smithyhttp.Request); ok {
						set(signed)(r)
					}
					return next.HandleBuild(ctx, in)
				}), middleware.After); err != nil {
				return err
			}
		}
		if len(after) == 0 {
			return nil
		}
		return stack.Finalize.Insert(middleware.FinalizeMiddlewareFunc("meteorExtraHeaders",
			func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
				if r, ok := in.Request.(*smithyhttp.Request); ok {
					set(after)(r)
				}
				return next.HandleFinalize(ctx, in)
			}), "Signing", middleware.After)
	}
}
