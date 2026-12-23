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
	"time"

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
		block, why := imageBlock("image_url", url)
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

	out, err := g.scan(ctx, inputType, content, req, nil)
	if err != nil {
		if svc, ok := errors.AsType[*hook.ServiceError](err); ok && svc.StatusCode == http.StatusBadRequest {
			return &guardrail.ImageNotScannedError{Detail: fmt.Sprintf("Guardrail '%s' could not evaluate the image: %s", g.base.Name, svc.Message)}
		}
		return err
	}
	if out.guardedImages() < len(images) {
		return &guardrail.ImageNotScannedError{Detail: fmt.Sprintf(
			"Guardrail '%s' did not report evaluating the image. "+
				"Bedrock evaluates images only for content filters that have the Image modality enabled.", g.base.Name)}
	}
	return nil
}

// scanAttachments checks the documents and images of a proxied request, before its texts, and refuses
// content Bedrock cannot check (LiteLLM's async_scan_request_attachments): letting it through would
// pass what the guardrail never saw. skip_unscannable_attachments lets it through.
func (g *Guardrail) scanAttachments(ctx context.Context, inputs guardrail.Inputs, req *hook.Request) error {
	var unscannable []string
	var documents, images []types.GuardrailContentBlock
	for _, a := range inputs.Attachments {
		if a.Text != "" {
			documents = append(documents, textBlock(a.Text))
		}
		switch {
		case a.Unscannable:
			unscannable = append(unscannable, a.Label)
		case a.Text != "":
		case a.Image != "":
			block, why := imageBlock(a.Label, a.Image)
			if why != "" {
				unscannable = append(unscannable, why)
				continue
			}
			images = append(images, block)
		default:
			unscannable = append(unscannable, a.Label)
		}
	}
	if len(unscannable) > 0 && !g.params.SkipUnscannableAttachments {
		return g.unscannable(ctx, unscannable, req)
	}
	if len(documents) > 0 {
		out, err := g.scan(ctx, guardrail.InputRequest, documents, req, nil)
		if err != nil {
			return err
		}
		if out.intervened() {
			// a document cannot be rewritten: what the guardrail would mask must not pass
			return g.unscannable(ctx, slices.Repeat([]string{"document (text the guardrail would mask)"}, len(documents)), req)
		}
	}
	for chunk := range slices.Chunk(images, maxImagesPerCall) {
		out, err := g.scan(ctx, guardrail.InputRequest, chunk, req, nil)
		if err != nil {
			return err
		}
		if missed := len(chunk) - out.guardedImages(); missed > 0 && !g.params.SkipUnscannableAttachments {
			// only a content filter with the Image modality evaluates images; LiteLLM lets the others through
			return g.unscannable(ctx, slices.Repeat([]string{"image (not evaluated by the guardrail)"}, missed), req)
		}
	}
	return nil
}

// unscannable is the block of a request for the attachments named by labels.
func (g *Guardrail) unscannable(ctx context.Context, labels []string, req *hook.Request) error {
	logged := make([]any, len(labels))
	for i, l := range labels {
		logged[i] = l
	}
	guardrail.Record(ctx, guardrail.Finding{Status: hook.GuardrailIntervened, Response: map[string]any{"unscannable_attachments": logged}, Start: time.Now()})
	return g.policyBlock(fmt.Sprintf("Bedrock guardrail cannot scan %d attachment(s) (%s), so the request was blocked",
		len(labels), strings.Join(slices.Compact(slices.Sorted(slices.Values(labels))), ", ")), req)
}

// policyBlock is the block of a request for reason (BedrockGuardrail._policy_block_exception): a
// 400, or the reason as the reply with disable_exception_on_block.
func (g *Guardrail) policyBlock(reason string, req *hook.Request) error {
	if g.params.DisableExceptionOnBlock {
		return g.reply(reason, req)
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: map[string]any{
		"error":               "Violated guardrail policy",
		"reason":              reason,
		"guardrailIdentifier": g.params.GuardrailIdentifier,
		"guardrailVersion":    g.params.GuardrailVersion,
	}}
}

// imageBlock is the ApplyGuardrail content of the image data URL of an attachment named label, or why
// it cannot be one (LiteLLM's _classify_data_uri). The format sent is the one the bytes have.
func imageBlock(label, url string) (types.GuardrailContentBlock, string) {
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
