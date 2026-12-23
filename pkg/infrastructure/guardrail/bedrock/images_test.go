package bedrock_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func pngDataURL(t *testing.T, w, h int) (string, string) {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(buf.Bytes())
	return "data:image/png;base64," + b64, b64
}

func scan(t *testing.T, g guardrail.Guardrail, images ...string) (*hook.Request, error) {
	t.Helper()
	s, ok := g.(guardrail.ImageScanner)
	if !ok {
		t.Fatal("the Bedrock guardrail scans no images")
	}
	req := &hook.Request{Body: map[string]any{}}
	return req, guardrail.ScanImages(context.Background(), s, images, req, guardrail.InputRequest, guardrail.PreCall)
}

func TestScanImagesSendsTheImage(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[],"guardrailCoverage":{"images":{"guarded":1,"total":1}}}`)
	g := newGuardrail(t, srv.URL, nil)
	url, b64 := pngDataURL(t, 2, 2)
	req, err := scan(t, g, url)
	if err != nil {
		t.Fatal(err)
	}
	got := reqs()
	if len(got) != 1 || got[0].Body["source"] != "INPUT" {
		t.Fatalf("requests = %+v", got)
	}
	content := got[0].Body["content"].([]any)[0].(map[string]any)["image"].(map[string]any)
	if content["format"] != "png" || content["source"].(map[string]any)["bytes"] != b64 {
		t.Fatalf("content = %v", content)
	}
	info := req.GuardrailInformation[0]
	if info.GuardrailStatus != hook.GuardrailSuccess {
		t.Fatalf("status = %v", info.GuardrailStatus)
	}
	if cov := info.GuardrailResponse.(map[string]any)["guardrailCoverage"]; cov == nil {
		t.Fatalf("the coverage is not recorded: %v", info.GuardrailResponse)
	}
}

// Bedrock evaluates an image only with a content filter that has the image modality: an image it
// did not guard is not let through.
func TestScanImagesNotGuarded(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[],"guardrailCoverage":{"images":{"guarded":0,"total":1}}}`)
	g := newGuardrail(t, srv.URL, nil)
	url, _ := pngDataURL(t, 2, 2)
	req, err := scan(t, g, url)
	var notScanned *guardrail.ImageNotScannedError
	if !errors.As(err, &notScanned) || !strings.Contains(notScanned.Detail, "Guardrail 'bedrock-guard' did not report evaluating the image.") {
		t.Fatalf("err = %v", err)
	}
	if req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailNotRun {
		t.Fatalf("status = %v", req.GuardrailInformation[0].GuardrailStatus)
	}
}

func TestScanImagesBlocks(t *testing.T) {
	t.Parallel()
	srv, _ := fakeBedrock(t, 200, `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"blocked"}],
	  "assessments":[{"contentPolicy":{"filters":[{"type":"VIOLENCE","confidence":"HIGH","action":"BLOCKED"}]}}],
	  "guardrailCoverage":{"images":{"guarded":1,"total":1}}}`)
	g := newGuardrail(t, srv.URL, nil)
	url, _ := pngDataURL(t, 2, 2)
	if _, err := scan(t, g, url); !guardrail.IsBlock(err) {
		t.Fatalf("err = %v", err)
	}
}

// An image Bedrock cannot take is refused before the call.
func TestScanImagesUnscannable(t *testing.T) {
	t.Parallel()
	big, _ := pngDataURL(t, 8001, 1)
	jpegHeaderPNG := strings.Replace(must(pngDataURL(t, 2, 2)), "image/png", "image/jpeg", 1)
	gif := "data:image/gif;base64," + base64.StdEncoding.EncodeToString([]byte("GIF89a"))
	cases := map[string]string{
		"https://example.com/cat.png":        "image_url (remote URL or file id)",
		"data:image/png,rawbytes":            "image_url (not base64)",
		gif:                                  "image_url (image/gif)",
		"data:image/png;base64,!!!":          "image_url (invalid base64)",
		"data:image/png;base64,QUJD":         "image_url (not PNG or JPEG data)",
		big:                                  "image_url (over 8000 pixels)",
		"data:image/png;base64," + over4MB(): "image_url (over 4 MB)",
	}
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[]}`)
	g := newGuardrail(t, srv.URL, nil)
	for url, label := range cases {
		_, err := scan(t, g, url)
		var notScanned *guardrail.ImageNotScannedError
		if !errors.As(err, &notScanned) || !strings.Contains(notScanned.Detail, "cannot scan this image: "+label+".") {
			t.Errorf("%.40s: err = %v", url, err)
		}
	}
	// the sniffed format is sent, whatever the data URL says
	if _, err := scan(t, g, jpegHeaderPNG); err == nil || len(reqs()) != 1 {
		t.Fatalf("err = %v, requests %d", err, len(reqs()))
	}
	if f := reqs()[0].Body["content"].([]any)[0].(map[string]any)["image"].(map[string]any)["format"]; f != "png" {
		t.Errorf("format = %v", f)
	}
}

func must(url, _ string) string { return url }

func over4MB() string {
	return base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 4<<20)...))
}

func applyInputs(t *testing.T, g guardrail.Guardrail, inputs guardrail.Inputs) (*hook.Request, error) {
	t.Helper()
	req := &hook.Request{Body: map[string]any{}, Model: "gpt-4o"}
	_, err := guardrail.Apply(context.Background(), g, inputs, req, guardrail.InputRequest, guardrail.PreCall)
	return req, err
}

// A proxied request with an image that Bedrock did not evaluate is refused, unless it may have what cannot be checked.
func TestRequestImagesNotEvaluated(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[],"guardrailCoverage":{"images":{"guarded":1,"total":2}}}`)
	url, _ := pngDataURL(t, 2, 2)
	inputs := guardrail.Inputs{Texts: []string{"hi"}, Attachments: []guardrail.Attachment{{Label: "image", Image: url}, {Label: "image", Image: url}}}
	req, err := applyInputs(t, newGuardrail(t, srv.URL, nil), inputs)
	if !guardrail.IsBlock(err) || !strings.Contains(err.Error(), "cannot scan 1 attachment(s) (image (not evaluated by the guardrail))") || len(reqs()) != 1 {
		t.Fatalf("err = %v, %d requests", err, len(reqs()))
	}
	if info := req.GuardrailInformation; len(info) != 2 || info[0].GuardrailStatus != hook.GuardrailNotRun || info[1].GuardrailStatus != hook.GuardrailIntervened {
		t.Errorf("logged %v", info)
	}
	req, err = applyInputs(t, newGuardrail(t, srv.URL, map[string]any{"skip_unscannable_attachments": true}), inputs)
	if err != nil || len(reqs()) != 3 || req.GuardrailInformation[0].GuardrailStatus != hook.GuardrailNotRun {
		t.Errorf("err = %v, %d requests", err, len(reqs()))
	}
}

// The images of a proxied request are checked before its texts (LiteLLM's
// async_scan_request_attachments in the pre_call hook).
func TestRequestImagesAreScanned(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[],"guardrailCoverage":{"images":{"guarded":1,"total":1}}}`)
	g := newGuardrail(t, srv.URL, nil)
	url, b64 := pngDataURL(t, 2, 2)
	if _, err := applyInputs(t, g, guardrail.Inputs{Texts: []string{"hi"}, Attachments: []guardrail.Attachment{{Label: "image", Image: url}}}); err != nil {
		t.Fatal(err)
	}
	got := reqs()
	if len(got) != 2 {
		t.Fatalf("%d requests, want the images then the texts", len(got))
	}
	image := got[0].Body["content"].([]any)[0].(map[string]any)["image"].(map[string]any)
	if image["source"].(map[string]any)["bytes"] != b64 || got[0].Body["source"] != "INPUT" {
		t.Errorf("image request %v", got[0].Body)
	}
	if text := got[1].Body["content"].([]any)[0].(map[string]any)["text"].(map[string]any)["text"]; text != "hi" {
		t.Errorf("text request %v", got[1].Body)
	}
}

func TestRequestImageIsBlocked(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"blocked image"}],
	  "assessments":[{"contentPolicy":{"filters":[{"type":"VIOLENCE","confidence":"HIGH","action":"BLOCKED"}]}}]}`)
	g := newGuardrail(t, srv.URL, nil)
	url, _ := pngDataURL(t, 2, 2)
	_, err := applyInputs(t, g, guardrail.Inputs{Texts: []string{"hi"}, Attachments: []guardrail.Attachment{{Label: "image", Image: url}}})
	var httpErr *hook.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != 400 {
		t.Fatalf("err = %v", err)
	}
	if n := len(reqs()); n != 1 {
		t.Errorf("%d requests: the texts were sent after the images were blocked", n)
	}
}

// Content Bedrock cannot check (an image by URL or file id, a file, audio, a PDF) blocks the
// request rather than passing unchecked, unless skip_unscannable_attachments lets it through.
func TestUnscannableAttachmentsBlock(t *testing.T) {
	t.Parallel()
	srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[]}`)
	g := newGuardrail(t, srv.URL, nil)
	inputs := guardrail.Inputs{Texts: []string{"hi"}, Attachments: []guardrail.Attachment{
		{Label: "input_file"}, {Label: "input_image", Image: "data:image/gif;base64,R0lG"}, {Label: "input_file"},
	}}
	req, err := applyInputs(t, g, inputs)
	var httpErr *hook.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != 400 {
		t.Fatalf("err = %v", err)
	}
	detail, _ := httpErr.Detail.(map[string]any)
	want := "Bedrock guardrail cannot scan 3 attachment(s) (input_file, input_image (image/gif)), so the request was blocked"
	if detail["reason"] != want || detail["error"] != "Violated guardrail policy" || detail["guardrailIdentifier"] != "gid" {
		t.Errorf("detail %v", detail)
	}
	if len(reqs()) != 0 {
		t.Error("Bedrock was called for a request that is refused")
	}
	info := req.GuardrailInformation[0]
	if info.GuardrailStatus != hook.GuardrailIntervened {
		t.Errorf("status %s", info.GuardrailStatus)
	}
	if resp, _ := info.GuardrailResponse.(map[string]any); len(resp["unscannable_attachments"].([]any)) != 3 {
		t.Errorf("logged %v", info.GuardrailResponse)
	}

	// disable_exception_on_block answers the block as a reply
	g = newGuardrail(t, srv.URL, map[string]any{"disable_exception_on_block": true})
	_, err = applyInputs(t, g, inputs)
	var block *hook.ModifyResponseError
	if !errors.As(err, &block) || block.Message != want {
		t.Errorf("err = %v", err)
	}

	g = newGuardrail(t, srv.URL, map[string]any{"skip_unscannable_attachments": true})
	// the title of a document that cannot be checked can be
	inputs.Attachments = append(inputs.Attachments, guardrail.Attachment{Label: "document", Text: "a title", Unscannable: true})
	if _, err := applyInputs(t, g, inputs); err != nil {
		t.Fatal(err)
	}
	if n := len(reqs()); n != 2 {
		t.Errorf("%d requests, want one for the title and one for the texts", n)
	}
	_, err = applyInputs(t, newGuardrail(t, srv.URL, nil), guardrail.Inputs{Attachments: inputs.Attachments[3:]})
	if !errors.As(err, &httpErr) || !strings.Contains(fmt.Sprint(httpErr.Detail), "cannot scan 1 attachment(s) (document)") {
		t.Errorf("a document that has a title: %v", err)
	}
}

// The texts of documents are checked in a call of their own. A document cannot be rewritten, so what
// the guardrail would mask blocks as what it blocks does.
func TestRequestDocuments(t *testing.T) {
	t.Parallel()
	const masked = `{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"{NAME}"}],
	  "assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"type":"NAME","match":"Ann","action":"ANONYMIZED"}]}}]}`
	for _, tc := range []struct {
		name, answer string
		requests     int
		reason       any
		statuses     string
	}{
		{"clean", `{"action":"NONE","outputs":[],"assessments":[]}`, 2, nil, "success,success"},
		{"mask", masked, 1, "Bedrock guardrail cannot scan 1 attachment(s) (document (text the guardrail would mask)), so the request was blocked", "success,guardrail_intervened"},
		{"block", blockedResponse, 1, nil, "guardrail_intervened"},
	} {
		srv, reqs := fakeBedrock(t, 200, tc.answer)
		g := newGuardrail(t, srv.URL, nil)
		req, err := applyInputs(t, g, guardrail.Inputs{Texts: []string{"hi"}, Attachments: []guardrail.Attachment{{Label: "document", Text: "by Ann"}}})
		if (err != nil) != (tc.name != "clean") {
			t.Errorf("%s: err = %v", tc.name, err)
		}
		if he, ok := errors.AsType[*hook.HTTPError](err); ok && he.Detail.(map[string]any)["reason"] != tc.reason {
			t.Errorf("%s: detail %v", tc.name, he.Detail)
		}
		if got := reqs(); len(got) != tc.requests || got[0].Body["content"].([]any)[0].(map[string]any)["text"].(map[string]any)["text"] != "by Ann" {
			t.Errorf("%s: requests %v", tc.name, got)
		}
		var statuses []string
		for _, info := range req.GuardrailInformation {
			statuses = append(statuses, string(info.GuardrailStatus))
		}
		if strings.Join(statuses, ",") != tc.statuses {
			t.Errorf("%s: logged %v, want %s", tc.name, statuses, tc.statuses)
		}
	}
}
