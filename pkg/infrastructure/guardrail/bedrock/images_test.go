package bedrock_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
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
	big, _ := pngDataURL(t, 8001, 1)
	jpegHeaderPNG := strings.Replace(must(pngDataURL(t, 2, 2)), "image/png", "image/jpeg", 1)
	gif := "data:image/gif;base64," + base64.StdEncoding.EncodeToString([]byte("GIF89a"))
	cases := map[string]string{
		"https://example.com/cat.png":        "image (remote URL or file id)",
		"data:image/png,rawbytes":            "image (not base64)",
		gif:                                  "image (image/gif)",
		"data:image/png;base64,!!!":          "image (invalid base64)",
		"data:image/png;base64,QUJD":         "image (not PNG or JPEG data)",
		big:                                  "image (over 8000 pixels)",
		"data:image/png;base64," + over4MB(): "image (over 4 MB)",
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
