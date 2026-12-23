// Package bedrock is the Amazon Bedrock guardrail, ported from LiteLLM's BedrockGuardrail
// (litellm/proxy/guardrails/guardrail_hooks/bedrock_guardrails.py). It calls the ApplyGuardrail API
// through the AWS SDK for Go v2.
//
// A request is checked as source INPUT and a response as source OUTPUT. When Bedrock intervenes:
//   - an assessment with action BLOCKED blocks: HTTP 400 {"error": "Violated guardrail policy", ...},
//     or, with disable_exception_on_block, a successful response whose text is Bedrock's message;
//   - otherwise (ANONYMIZED) the texts are replaced by the masked texts Bedrock returns.
//
// The images and documents of a request are checked before its texts, in calls of their own; what
// Bedrock cannot check (a file, audio, an image by URL) blocks it (see scanAttachments).
//
// Not ported yet: InvokeGuardrailChecks (`checks`), contextual grounding qualifiers, splitting inputs
// that are too large, scan_tool_calls_as_text, experimental_use_latest_role_message_only and
// per-request extra_body.
package bedrock

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go/auth/bearer"
	"github.com/aws/smithy-go/middleware"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/awsconfig"
)

// Provider is the `guardrail` value of a Bedrock entry in the config.
const Provider = "bedrock"

// SupportedEventHooks are the modes a Bedrock guardrail accepts.
var SupportedEventHooks = []guardrail.EventHook{
	guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall, guardrail.LoggingOnly,
}

// Params are the litellm_params of a Bedrock guardrail entry (the same keys as LiteLLM).
type Params struct {
	GuardrailIdentifier     string `json:"guardrailIdentifier"`
	GuardrailVersion        string `json:"guardrailVersion"`
	DisableExceptionOnBlock bool   `json:"disable_exception_on_block"`
	// SkipUnscannableAttachments lets a request through with content Bedrock cannot check (a file,
	// audio, an image by URL or file id), unchecked, instead of blocking it.
	SkipUnscannableAttachments bool `json:"skip_unscannable_attachments"`
	// OutputScope is INTERVENTIONS (default) or FULL.
	OutputScope string `json:"outputScope"`

	AWSRegionName             string `json:"aws_region_name"`
	AWSAccessKeyID            string `json:"aws_access_key_id"`
	AWSSecretAccessKey        string `json:"aws_secret_access_key"`
	AWSSessionToken           string `json:"aws_session_token"`
	AWSProfileName            string `json:"aws_profile_name"`
	AWSRoleName               string `json:"aws_role_name"`
	AWSSessionName            string `json:"aws_session_name"`
	AWSExternalID             string `json:"aws_external_id"`
	AWSBedrockRuntimeEndpoint string `json:"aws_bedrock_runtime_endpoint"`
	// APIKey is a Bedrock API key (bearer token); it replaces SigV4.
	APIKey string `json:"api_key"`
	// Checks selects LiteLLM's InvokeGuardrailChecks mode, which is not supported.
	Checks any `json:"checks"`
}

// Guardrail is a Bedrock guardrail.
type Guardrail struct {
	base   guardrail.Base
	params Params
	client *bedrockruntime.Client
}

var _ guardrail.Guardrail = (*Guardrail)(nil)

// New builds a Bedrock guardrail from its config entry. It is the guardrail.Factory of "bedrock".
func New(base guardrail.Base, raw guardrail.Params) (guardrail.Guardrail, error) {
	var p Params
	if err := raw.Decode(&p); err != nil {
		return nil, fmt.Errorf("bedrock guardrail %s: %w", base.Name, err)
	}
	base.Provider = Provider
	if err := base.Validate(SupportedEventHooks); err != nil {
		return nil, err
	}
	if p.Checks != nil {
		return nil, fmt.Errorf("bedrock guardrail %s: `checks` (InvokeGuardrailChecks) is not supported yet", base.Name)
	}
	if p.GuardrailIdentifier == "" || p.GuardrailVersion == "" {
		return nil, fmt.Errorf("bedrock guardrail %s: guardrailIdentifier and guardrailVersion are required", base.Name)
	}
	client, err := newClient(context.Background(), p)
	if err != nil {
		return nil, fmt.Errorf("bedrock guardrail %s: %w", base.Name, err)
	}
	return &Guardrail{base: base, params: p, client: client}, nil
}

// Base implements guardrail.Guardrail.
func (g *Guardrail) Base() *guardrail.Base { return &g.base }

func newClient(ctx context.Context, p Params) (*bedrockruntime.Client, error) {
	cfg, err := awsconfig.FromCredentials(ctx, awsconfig.Credentials{
		Region:          p.AWSRegionName,
		AccessKeyID:     p.AWSAccessKeyID,
		SecretAccessKey: p.AWSSecretAccessKey,
		SessionToken:    p.AWSSessionToken,
		ProfileName:     p.AWSProfileName,
		RoleName:        p.AWSRoleName,
		SessionName:     p.AWSSessionName,
		ExternalID:      p.AWSExternalID,
	})
	if err != nil {
		return nil, err
	}
	return bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		// call retries what LiteLLM retries, and reads the answer as it came
		o.Retryer = aws.NopRetryer{}
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Deserialize.Add(keepAnswer, middleware.After)
		})
		if p.AWSBedrockRuntimeEndpoint != "" {
			o.BaseEndpoint = aws.String(p.AWSBedrockRuntimeEndpoint)
		}
		if p.APIKey != "" {
			o.BearerAuthTokenProvider = bearer.TokenProviderFunc(func(context.Context) (bearer.Token, error) {
				return bearer.Token{Value: p.APIKey}, nil
			})
			o.AuthSchemePreference = []string{"httpBearerAuth"}
		}
	}), nil
}

// ApplyGuardrail implements guardrail.Guardrail (BedrockGuardrail.apply_guardrail).
func (g *Guardrail) ApplyGuardrail(ctx context.Context, inputs guardrail.Inputs, req *hook.Request, inputType guardrail.InputType) (guardrail.Inputs, error) {
	if inputType == guardrail.InputRequest {
		if err := g.scanAttachments(ctx, inputs, req); err != nil {
			return inputs, err
		}
	}
	// Bedrock rejects empty content, so empty texts are not sent and keep their position.
	var positions []int
	var content []types.GuardrailContentBlock
	for i, text := range inputs.Texts {
		if text == "" {
			continue
		}
		positions = append(positions, i)
		content = append(content, textBlock(text))
	}
	if len(content) == 0 {
		return inputs, nil
	}

	out, err := g.scan(ctx, inputType, content, req)
	if err != nil {
		return inputs, err
	}

	masked := out.texts()
	if len(masked) == 0 {
		return inputs, nil
	}
	if len(masked) != len(positions) {
		// Writing the masked texts to the wrong positions would corrupt the request, and keeping the
		// originals would pass on what Bedrock masked: fail closed.
		return inputs, serviceError(http.StatusInternalServerError,
			fmt.Sprintf("bedrock returned %d masked texts for %d texts; cannot apply the masking", len(masked), len(positions)))
	}
	texts := append([]string(nil), inputs.Texts...)
	for i, pos := range positions {
		texts[pos] = masked[i]
	}
	inputs.Texts = texts
	return inputs, nil
}

func textBlock(text string) types.GuardrailContentBlock {
	return &types.GuardrailContentBlockMemberText{Value: types.GuardrailTextBlock{Text: aws.String(text)}}
}

// scan sends content to ApplyGuardrail, records what it answered, and blocks when it says so.
func (g *Guardrail) scan(ctx context.Context, inputType guardrail.InputType, content []types.GuardrailContentBlock, req *hook.Request) (answer, error) {
	start := time.Now()
	out, err := g.call(ctx, inputType, content)
	finding := guardrail.Finding{Status: hook.GuardrailSuccess, Start: start}
	defer func() { guardrail.Record(ctx, finding) }()
	if err != nil {
		finding.Status = hook.GuardrailFailedToRespond
		finding.Response = map[string]any{"error": err.Message}
		return nil, err
	}
	finding.Response = map[string]any(out)
	finding.Detail = out.detail()
	finding.Detail.Region = g.client.Options().Region
	if out.blocks() {
		finding.Status = hook.GuardrailIntervened
		return nil, g.blockError(out, req)
	}
	if out.failed() {
		finding.Status = hook.GuardrailFailedToRespond
	} else if out.guardedImages() < images(content) {
		finding.Status = hook.GuardrailNotRun
	}
	if masked := out.outputs(); len(masked) > 0 {
		// LiteLLM logs the masked texts under both of the names Bedrock's API has had for them
		logged := maps.Clone(out)
		logged["output"] = masked
		finding.Response = map[string]any(logged)
	}
	return out, nil
}

// images counts the images of content.
func images(content []types.GuardrailContentBlock) int {
	n := 0
	for _, c := range content {
		if _, ok := c.(*types.GuardrailContentBlockMemberImage); ok {
			n++
		}
	}
	return n
}

// The retries of a call Bedrock throttled: how many, and the wait before the first, which doubles.
const (
	throttleRetries = 3
	throttleBackoff = 500 * time.Millisecond
)

// call sends content to ApplyGuardrail, as the request (source INPUT) or the response (OUTPUT). A
// throttled call is retried, as LiteLLM does; any other failure is final.
func (g *Guardrail) call(ctx context.Context, inputType guardrail.InputType, content []types.GuardrailContentBlock) (answer, *hook.ServiceError) {
	source := types.GuardrailContentSourceInput
	if inputType == guardrail.InputResponse {
		source = types.GuardrailContentSourceOutput
	}
	in := &bedrockruntime.ApplyGuardrailInput{
		GuardrailIdentifier: aws.String(g.params.GuardrailIdentifier),
		GuardrailVersion:    aws.String(g.params.GuardrailVersion),
		Source:              source,
		Content:             content,
	}
	if g.params.OutputScope != "" {
		in.OutputScope = types.GuardrailOutputScope(g.params.OutputScope)
	}
	for attempt := 0; ; attempt++ {
		var raw rawAnswer
		_, err := g.client.ApplyGuardrail(context.WithValue(ctx, rawAnswerKey{}, &raw), in)
		if raw.status == http.StatusOK {
			var out answer
			if err := json.Unmarshal(raw.body, &out); err != nil {
				return nil, serviceError(http.StatusInternalServerError, "Bedrock guardrail request failed: "+err.Error())
			}
			return out, nil
		}
		if raw.status == 0 {
			return nil, serviceError(http.StatusInternalServerError, "Bedrock guardrail request failed: "+err.Error())
		}
		message := raw.message()
		if raw.status != http.StatusTooManyRequests || tooLarge(message) || attempt == throttleRetries {
			return nil, serviceError(raw.status, message)
		}
		select {
		case <-ctx.Done():
			return nil, serviceError(http.StatusInternalServerError, "Bedrock guardrail request failed: "+ctx.Err().Error())
		case <-time.After(throttleBackoff << attempt):
		}
	}
}

func (g *Guardrail) blockError(out answer, req *hook.Request) error {
	message := strings.Join(out.texts(), "")
	if g.params.DisableExceptionOnBlock {
		return g.reply(message, req)
	}
	detail := map[string]any{
		"error":                      "Violated guardrail policy",
		"bedrock_guardrail_response": message,
		"guardrailIdentifier":        g.params.GuardrailIdentifier,
		"guardrailVersion":           g.params.GuardrailVersion,
	}
	if assessments := out.blockedAssessments(); len(assessments) > 0 {
		detail["assessments"] = guardrail.Redact(assessments)
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: detail}
}

// reply is a block answered with message as the model's reply (disable_exception_on_block).
func (g *Guardrail) reply(message string, req *hook.Request) error {
	model := "bedrock-guardrail"
	if req != nil && req.Model != "" {
		model = req.Model
	}
	return &hook.ModifyResponseError{Message: message, Model: model, GuardrailName: g.base.Name}
}

// serviceError is a failure to respond, with Bedrock's status and message, as the HTTPException
// LiteLLM raises for it.
func serviceError(status int, message string) *hook.ServiceError {
	kind := "invalid_request_error"
	switch {
	case status == http.StatusUnauthorized:
		kind = "authentication_error"
	case status == http.StatusForbidden:
		kind = "permission_error"
	case status == http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case status >= http.StatusInternalServerError:
		kind = "internal_server_error"
	}
	return &hook.ServiceError{Service: "bedrock guardrail", StatusCode: status, Message: message, Class: hook.ClassHTTPException, Type: kind}
}
