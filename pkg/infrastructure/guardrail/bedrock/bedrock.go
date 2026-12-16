// Package bedrock is the Amazon Bedrock guardrail, ported from LiteLLM's BedrockGuardrail
// (litellm/proxy/guardrails/guardrail_hooks/bedrock_guardrails.py). It calls the ApplyGuardrail API
// through the AWS SDK for Go v2.
//
// A request is checked as source INPUT and a response as source OUTPUT. When Bedrock intervenes:
//   - an assessment with action BLOCKED blocks: HTTP 400 {"error": "Violated guardrail policy", ...},
//     or, with disable_exception_on_block, a successful response whose text is Bedrock's message;
//   - otherwise (ANONYMIZED) the texts are replaced by the masked texts Bedrock returns.
//
// Not ported yet: InvokeGuardrailChecks (`checks`), contextual grounding qualifiers, image scans,
// splitting inputs that are too large, experimental_use_latest_role_message_only and per-request
// extra_body.
package bedrock

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/auth/bearer"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Provider is the `guardrail` value of a Bedrock entry in the config.
const Provider = "bedrock"

// SupportedEventHooks are the modes a Bedrock guardrail accepts.
var SupportedEventHooks = []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.PostCall}

// Params are the litellm_params of a Bedrock guardrail entry (the same keys as LiteLLM).
type Params struct {
	GuardrailIdentifier     string `json:"guardrailIdentifier"`
	GuardrailVersion        string `json:"guardrailVersion"`
	DisableExceptionOnBlock bool   `json:"disable_exception_on_block"`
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

// API is the part of the Bedrock runtime client the guardrail uses.
type API interface {
	ApplyGuardrail(ctx context.Context, in *bedrockruntime.ApplyGuardrailInput, optFns ...func(*bedrockruntime.Options)) (*bedrockruntime.ApplyGuardrailOutput, error)
}

// Guardrail is a Bedrock guardrail.
type Guardrail struct {
	base   guardrail.Base
	params Params
	client API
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
	return NewWithClient(base, p, client), nil
}

// NewWithClient builds a Bedrock guardrail that calls client.
func NewWithClient(base guardrail.Base, p Params, client API) *Guardrail {
	base.Provider = Provider
	return &Guardrail{base: base, params: p, client: client}
}

// Base implements guardrail.Guardrail.
func (g *Guardrail) Base() *guardrail.Base { return &g.base }

// regionName follows LiteLLM: the param, else AWS_REGION_NAME, else AWS_REGION, else us-west-2.
func regionName(p Params) string {
	for _, v := range []string{p.AWSRegionName, os.Getenv("AWS_REGION_NAME"), os.Getenv("AWS_REGION")} {
		if v != "" {
			return v
		}
	}
	return "us-west-2"
}

func newClient(ctx context.Context, p Params) (*bedrockruntime.Client, error) {
	opts := []func(*config.LoadOptions) error{config.WithRegion(regionName(p))}
	if p.AWSProfileName != "" {
		opts = append(opts, config.WithSharedConfigProfile(p.AWSProfileName))
	}
	if p.AWSAccessKeyID != "" && p.AWSSecretAccessKey != "" {
		opts = append(opts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(p.AWSAccessKeyID, p.AWSSecretAccessKey, p.AWSSessionToken)))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	if p.AWSRoleName != "" {
		cfg.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(cfg), p.AWSRoleName,
			func(o *stscreds.AssumeRoleOptions) {
				if p.AWSSessionName != "" {
					o.RoleSessionName = p.AWSSessionName
				}
				if p.AWSExternalID != "" {
					o.ExternalID = aws.String(p.AWSExternalID)
				}
			}))
	}
	return bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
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
	// Bedrock rejects empty content, so empty texts are not sent and keep their position.
	var positions []int
	var content []types.GuardrailContentBlock
	for i, text := range inputs.Texts {
		if text == "" {
			continue
		}
		positions = append(positions, i)
		content = append(content, &types.GuardrailContentBlockMemberText{Value: types.GuardrailTextBlock{Text: aws.String(text)}})
	}
	if len(content) == 0 {
		return inputs, nil
	}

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
	out, err := g.client.ApplyGuardrail(ctx, in)
	if err != nil {
		return inputs, serviceError(err)
	}
	guardrail.RecordNativeResponse(ctx, redactMatches(responseJSON(out)))

	if shouldBlock(out) {
		return inputs, g.blockError(out, req)
	}

	masked := outputTexts(out)
	if len(masked) == 0 {
		return inputs, nil
	}
	if len(masked) != len(positions) {
		// Writing the masked texts to the wrong positions would corrupt the request, and keeping the
		// originals would pass on what Bedrock masked: fail closed.
		return inputs, &hook.ServiceError{
			Service:    "bedrock guardrail",
			StatusCode: http.StatusInternalServerError,
			Message:    fmt.Sprintf("bedrock returned %d masked texts for %d texts; cannot apply the masking", len(masked), len(positions)),
		}
	}
	texts := append([]string(nil), inputs.Texts...)
	for i, pos := range positions {
		texts[pos] = masked[i]
	}
	inputs.Texts = texts
	return inputs, nil
}

// outputTexts are the non-empty texts of the outputs (BedrockGuardrail._extract_masked_texts_from_response).
func outputTexts(out *bedrockruntime.ApplyGuardrailOutput) []string {
	var texts []string
	for _, o := range out.Outputs {
		if o.Text != nil && *o.Text != "" {
			texts = append(texts, *o.Text)
		}
	}
	return texts
}

// shouldBlock reports whether Bedrock intervened with a BLOCKED action; ANONYMIZED alone masks
// (BedrockGuardrail._should_raise_guardrail_blocked_exception).
func shouldBlock(out *bedrockruntime.ApplyGuardrailOutput) bool {
	if out.Action != types.GuardrailActionGuardrailIntervened {
		return false
	}
	return len(blockedAssessments(out)) > 0
}

func (g *Guardrail) blockError(out *bedrockruntime.ApplyGuardrailOutput, req *hook.Request) error {
	message := strings.Join(outputTexts(out), "")
	if g.params.DisableExceptionOnBlock {
		model := "bedrock-guardrail"
		if req != nil && req.Model != "" {
			model = req.Model
		}
		return &hook.ModifyResponseError{Message: message, Model: model, GuardrailName: g.base.Name}
	}
	detail := map[string]any{
		"error":                      "Violated guardrail policy",
		"bedrock_guardrail_response": message,
		"guardrailIdentifier":        g.params.GuardrailIdentifier,
		"guardrailVersion":           g.params.GuardrailVersion,
	}
	if assessments := blockedAssessments(out); len(assessments) > 0 {
		detail["assessments"] = redactMatches(assessments)
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: detail}
}

// serviceError turns an SDK error into a failure to respond, with Bedrock's status and message
// (BedrockGuardrail._parse_bedrock_guardrail_error_response).
func serviceError(err error) error {
	status := http.StatusInternalServerError
	if respErr, ok := errors.AsType[*awshttp.ResponseError](err); ok {
		status = respErr.HTTPStatusCode()
	}
	message := "Bedrock guardrail request failed: " + err.Error()
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorMessage() != "" {
		message = apiErr.ErrorMessage()
	}
	return &hook.ServiceError{Service: "bedrock guardrail", StatusCode: status, Message: message}
}
