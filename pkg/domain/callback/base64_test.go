package callback

import (
	"reflect"
	"strings"
	"testing"
)

func TestShortened(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("QUJD", 17)
	mb, kb := strings.Repeat("A", 2<<20), strings.Repeat("A", 2000)
	in := []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "see data:image/png;base64," + long + " and data:image/png;base64,QUJD"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + mb}},
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": kb}},
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": long[:64]}},
		map[string]any{"type": "file", "data": long},
	}}}
	want := []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "see data:image/png;base64,[base64_data truncated: 51B] and data:image/png;base64,QUJD"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,[base64_data truncated: 1.50MB]"}},
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "[base64_data truncated: 1.5KB]"}},
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": long[:64]}},
		map[string]any{"type": "file", "data": long},
	}}}
	if got := shortened(in); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if in[0].(map[string]any)["content"].([]any)[2].(map[string]any)["source"].(map[string]any)["data"] != kb {
		t.Error("the request was changed")
	}
}
