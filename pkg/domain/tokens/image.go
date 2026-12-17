package tokens

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// LiteLLM's limits on the inline images it reads (MAX_IMAGE_URL_DOWNLOAD_SIZE_MB, and the
// fallback size of a WebP it cannot read: DEFAULT_IMAGE_WIDTH, DEFAULT_IMAGE_HEIGHT).
const (
	maxImageBytes   = 50 * 1024 * 1024
	maxImageEncoded = 4 * ((maxImageBytes + 2) / 3)
	maxImageHeader  = 128
	defaultImageDim = 300
)

// imageSource is an image's (or an opaque document's) cost by its source, as LiteLLM's
// _anthropic_image_source_data makes a URL of it: inline base64 data, or the source's URL. A source
// without a type, or with a URL that is not a text, cannot be counted.
func imageSource(v any) (int, error) {
	src, ok := v.(map[string]any)
	if !ok {
		return 0, errUncountable
	}
	typ, ok := src["type"]
	if !ok {
		return 0, errUncountable
	}
	switch typ {
	case "base64":
		if !truthy(src["data"]) {
			return imageBase, nil
		}
		mediaType := "image/png"
		if truthy(src["media_type"]) {
			mediaType = pytext.Str(src["media_type"])
		}
		return inlineImageTokens("data:" + mediaType + ";base64," + pytext.Str(src["data"])), nil
	case "url":
		if !truthy(src["url"]) {
			return imageBase, nil
		}
		url, ok := src["url"].(string)
		if !ok {
			return 0, errUncountable
		}
		return inlineImageTokens(url), nil
	}
	return imageBase, nil
}

// imageURL is a chat completions image_url block: a URL, or a URL with the detail to price it at.
// LiteLLM fetches an http URL at high detail to read its size; meteor-llm never fetches one and
// prices it at the base.
func imageURL(v any) (int, error) {
	switch v := v.(type) {
	case string:
		if pytext.Strip(v) == "" {
			return 0, errUncountable
		}
		return inlineImageTokens(v), nil
	case map[string]any:
		detail, ok := v["detail"]
		if !ok {
			detail = "auto"
		}
		if !truthy(v["url"]) {
			return 0, errUncountable
		}
		url, isText := v["url"].(string)
		switch detail {
		case "low":
			return imageBase, nil
		case "auto", "high":
			if !isText {
				return 0, errUncountable
			}
			if detail == "high" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") &&
				!strings.Contains(url, ",") {
				return 0, errUncountable
			}
			return inlineImageTokens(url), nil
		}
	}
	return 0, errUncountable
}

// inlineImageTokens is LiteLLM's estimate of an image by its URL: by its tiles when it is inline
// data of a size that can be read, else the base.
func inlineImageTokens(url string) int {
	w, h, ok := inlineImageSize(url)
	if !ok {
		return imageBase
	}
	return ImageTokens(w, h)
}

// inlineImageSize reads the size of an image in a data URL, as LiteLLM's _auto_image_dimensions:
// only PNG, GIF, JPEG and WebP, only base64 of at most 50 MiB.
func inlineImageSize(url string) (w, h int, ok bool) {
	if !strings.HasPrefix(url, "data:image/") || utf8.RuneCountInString(url) > maxImageEncoded+maxImageHeader {
		return 0, 0, false
	}
	header, encoded, found := strings.Cut(url, ",")
	if !found || utf8.RuneCountInString(header) > maxImageHeader || !strings.HasSuffix(header, ";base64") ||
		len(encoded) > maxImageEncoded {
		return 0, 0, false
	}
	data, ok := decodeBase64(encoded)
	if !ok || len(data) > maxImageBytes {
		return 0, 0, false
	}
	w, h, ok = imageSize(data)
	return w, h, ok && w > 0 && h > 0
}

const base64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

// decodeBase64 is Python's b64decode(validate=True): nothing but the alphabet, then exactly the
// pads that complete the last quad. Nonzero trailing bits are accepted.
func decodeBase64(s string) ([]byte, bool) {
	body := strings.TrimRight(s, "=")
	if strings.ContainsFunc(body, func(r rune) bool { return !strings.ContainsRune(base64Alphabet, r) }) {
		return nil, false
	}
	if pads := len(s) - len(body); pads != [4]int{0, -1, 2, 1}[len(body)%4] {
		return nil, false
	}
	data, err := base64.RawStdEncoding.DecodeString(body)
	return data, err == nil
}

// imageSize is LiteLLM's _image_dimensions_from_bytes for the formats it reads.
func imageSize(b []byte) (w, h int, ok bool) {
	switch {
	case hasAt(b, 0, "\x89PNG\r\n\x1a\n"):
		if len(b) < 24 {
			return 0, 0, false
		}
		return int(binary.BigEndian.Uint32(b[16:])), int(binary.BigEndian.Uint32(b[20:])), true
	case hasAt(b, 0, "GIF8") && hasAt(b, 5, "a"):
		if len(b) < 10 {
			return 0, 0, false
		}
		return int(binary.LittleEndian.Uint16(b[6:])), int(binary.LittleEndian.Uint16(b[8:])), true
	case hasAt(b, 0, "\xff\xd8\xff"):
		return jpegSize(b)
	case hasAt(b, 4, "ftyp"): // HEIC, which LiteLLM does not read
		return 0, 0, false
	case hasAt(b, 0, "RIFF") && hasAt(b, 8, "WEBP"):
		return webpSize(b)
	}
	return 0, 0, false
}

// jpegSize walks the markers to the first start of frame, as LiteLLM does: skip the segment, skip
// fill bytes, read the marker and its length, until a SOF marker (not DHT, JPG or DAC).
func jpegSize(b []byte) (w, h int, ok bool) {
	pos, size := 0, 2
	for ftype := 0; ftype < 0xC0 || ftype > 0xCF || ftype == 0xC4 || ftype == 0xC8 || ftype == 0xCC; {
		pos = max(pos+size, 0)
		for {
			if pos >= len(b) {
				return 0, 0, false
			}
			ftype = int(b[pos])
			pos++
			if ftype != 0xFF {
				break
			}
		}
		if pos+2 > len(b) {
			return 0, 0, false
		}
		size = int(binary.BigEndian.Uint16(b[pos:])) - 2
		pos += 2
	}
	pos++
	if pos+4 > len(b) {
		return 0, 0, false
	}
	return int(binary.BigEndian.Uint16(b[pos+2:])), int(binary.BigEndian.Uint16(b[pos:])), true
}

// webpSize reads the canvas of an extended, lossy or lossless WebP; another one is taken as
// LiteLLM's default size.
func webpSize(b []byte) (w, h int, ok bool) {
	switch {
	case hasAt(b, 12, "VP8X"):
		if len(b) < 30 {
			return 0, 0, false
		}
		return uint24(b[24:]) + 1, uint24(b[27:]) + 1, true
	case hasAt(b, 12, "VP8 "):
		if len(b) < 30 {
			return 0, 0, false
		}
		return int(binary.LittleEndian.Uint16(b[26:]) & 0x3FFF), int(binary.LittleEndian.Uint16(b[28:]) & 0x3FFF), true
	case hasAt(b, 12, "VP8L"):
		if len(b) < 25 {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(b[21:])
		return int(bits&0x3FFF) + 1, int(bits>>14&0x3FFF) + 1, true
	}
	return defaultImageDim, defaultImageDim, true
}

func uint24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }

func hasAt(b []byte, at int, s string) bool {
	return len(b) >= at+len(s) && string(b[at:at+len(s)]) == s
}

// truthy is Python's truth of a JSON value.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	n := pytext.Number(v)
	return n != "" && n != "0" && n != "-0" && n != "0.0" && n != "-0.0"
}
