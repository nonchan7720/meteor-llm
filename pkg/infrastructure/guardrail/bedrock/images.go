package bedrock

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // registers the JPEG header reader for image.DecodeConfig
	_ "image/png"  // registers the PNG header reader for image.DecodeConfig
	"net/http"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The limits of an image ApplyGuardrail takes, and of the images one call takes.
const (
	maxImageBytes      = 4 << 20
	maxImageSidePixels = 8000
	maxImagesPerCall   = 20
)

var _ guardrail.ImageScanner = (*Guardrail)(nil)

// ScanImages implements guardrail.ImageScanner (LiteLLM's scan_images with
// BedrockGuardrail.async_scan_images): the images are sent to ApplyGuardrail on their own, and pass
// only when Bedrock reports that it guarded every one of them.
func (g *Guardrail) ScanImages(ctx context.Context, images []string, req *hook.Request, inputType guardrail.InputType) error {
	content := make([]types.GuardrailContentBlock, 0, len(images))
	var unscannable []string
	for _, url := range images {
		block, why := imageBlock(url)
		if why != "" {
			unscannable = append(unscannable, why)
			continue
		}
		content = append(content, block)
	}
	if len(unscannable) > 0 {
		slices.Sort(unscannable)
		return &guardrail.ImageNotScannedError{Detail: fmt.Sprintf(
			"Guardrail '%s' cannot scan this image: %s. Send it inline as a base64 PNG or JPEG data URL under 4 MB.",
			g.base.Name, strings.Join(slices.Compact(unscannable), ", "))}
	}

	out, err := g.call(ctx, inputType, content)
	if err != nil {
		if svc, ok := errors.AsType[*hook.ServiceError](err); ok && svc.StatusCode == http.StatusBadRequest {
			return &guardrail.ImageNotScannedError{Detail: fmt.Sprintf("Guardrail '%s' could not evaluate the image: %s", g.base.Name, svc.Message)}
		}
		return err
	}
	guardrail.RecordNativeResponse(ctx, responseJSON(out))
	if shouldBlock(out) {
		return g.blockError(out, req)
	}
	var guarded int32
	if c := out.GuardrailCoverage; c != nil && c.Images != nil && c.Images.Guarded != nil {
		guarded = *c.Images.Guarded
	}
	if int(guarded) < len(images) {
		return &guardrail.ImageNotScannedError{Detail: fmt.Sprintf(
			"Guardrail '%s' did not report evaluating the image. "+
				"Bedrock evaluates images only for content filters that have the Image modality enabled.", g.base.Name)}
	}
	return nil
}

// scanAttachments checks the images of a proxied request, before its texts, and refuses content
// Bedrock cannot check (LiteLLM's async_scan_request_attachments): letting it through would pass
// what the guardrail never saw. skip_unscannable_attachments lets it through.
func (g *Guardrail) scanAttachments(ctx context.Context, inputs guardrail.Inputs, req *hook.Request) error {
	unscannable := slices.Clone(inputs.Attachments)
	var images []types.GuardrailContentBlock
	for _, url := range inputs.Images {
		block, why := imageBlock(url)
		if why != "" {
			unscannable = append(unscannable, why)
			continue
		}
		images = append(images, block)
	}
	if len(unscannable) > 0 && !g.params.SkipUnscannableAttachments {
		logged := make([]any, len(unscannable))
		for i, u := range unscannable {
			logged[i] = u
		}
		guardrail.RecordNativeResponse(ctx, map[string]any{"unscannable_attachments": logged})
		labels := slices.Compact(slices.Sorted(slices.Values(unscannable)))
		return g.policyBlock(fmt.Sprintf("Bedrock guardrail cannot scan %d attachment(s) (%s), so the request was blocked",
			len(unscannable), strings.Join(labels, ", ")), req)
	}
	for chunk := range slices.Chunk(images, maxImagesPerCall) {
		out, err := g.call(ctx, guardrail.InputRequest, chunk)
		if err != nil {
			return err
		}
		guardrail.RecordNativeResponse(ctx, responseJSON(out))
		if shouldBlock(out) {
			return g.blockError(out, req)
		}
	}
	return nil
}

// policyBlock is the block of a request for reason (BedrockGuardrail._policy_block_exception): a
// 400, or the reason as the reply with disable_exception_on_block.
func (g *Guardrail) policyBlock(reason string, req *hook.Request) error {
	if g.params.DisableExceptionOnBlock {
		model := "bedrock-guardrail"
		if req != nil && req.Model != "" {
			model = req.Model
		}
		return &hook.ModifyResponseError{Message: reason, Model: model, GuardrailName: g.base.Name}
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{
		"error":               "Violated guardrail policy",
		"reason":              reason,
		"guardrailIdentifier": g.params.GuardrailIdentifier,
		"guardrailVersion":    g.params.GuardrailVersion,
	}}
}

// imageBlock is the ApplyGuardrail content of an image data URL, or why it cannot be one
// (LiteLLM's _classify_data_uri). The format sent is the one the bytes have.
func imageBlock(url string) (types.GuardrailContentBlock, string) {
	const label = "image"
	rest, ok := strings.CutPrefix(url, "data:")
	if !ok {
		return nil, label + " (remote URL or file id)"
	}
	header, payload, _ := strings.Cut(rest, ",")
	params := strings.Split(strings.ToLower(header), ";")
	if !slices.Contains(params[1:], "base64") {
		return nil, label + " (not base64)"
	}
	switch mime := params[0]; mime {
	case "image/png", "image/jpeg", "image/jpg":
	case "":
		return nil, label
	default:
		return nil, fmt.Sprintf("%s (%.40s)", label, mime)
	}
	encoded := standardBase64(payload)
	if len(encoded) > (maxImageBytes+2)/3*4 {
		return nil, label + " (over 4 MB)"
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return nil, label + " (invalid base64)"
	}
	if len(data) > maxImageBytes {
		return nil, label + " (over 4 MB)"
	}
	var format types.GuardrailImageFormat
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		format = types.GuardrailImageFormatPng
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		format = types.GuardrailImageFormatJpeg
	default:
		return nil, label + " (not PNG or JPEG data)"
	}
	// a header that cannot be read is left for Bedrock to judge
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && max(cfg.Width, cfg.Height) > maxImageSidePixels {
		return nil, fmt.Sprintf("%s (over %d pixels)", label, maxImageSidePixels)
	}
	return &types.GuardrailContentBlockMemberImage{Value: types.GuardrailImageBlock{
		Format: format,
		Source: &types.GuardrailImageSourceMemberBytes{Value: data},
	}}, ""
}

// standardBase64 is payload in padded standard base64, whitespace removed and the URL-safe
// alphabet accepted.
func standardBase64(payload string) string {
	compact := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			return -1
		case '-':
			return '+'
		case '_':
			return '/'
		}
		return r
	}, payload)
	if n := len(compact) % 4; n != 0 {
		compact += strings.Repeat("=", 4-n)
	}
	return compact
}
