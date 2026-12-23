// Package datadog is LiteLLM's datadog callback (DataDogLogger): the StandardLoggingPayload of
// each call is sent to the Datadog logs intake (/api/v2/logs), gzip-compressed, in batches.
//
// It is configured from the environment as in LiteLLM: DD_API_KEY and DD_SITE for the direct API,
// or LITELLM_DD_AGENT_HOST (and LITELLM_DD_AGENT_PORT) for a Datadog agent; DD_BASE_URL overrides
// the intake. DD_SOURCE, DD_SERVICE, DD_ENV, DD_VERSION, HOSTNAME, POD_NAME and DD_TAGS fill the
// log entry and its tags; DD_BATCH_SIZE sets the batch size (at most 1000).
package datadog

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/batch"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/redact"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/redirect"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/safejson"
)

// Name is the callback name.
const Name = "datadog"

const (
	// maxBatchSize is Datadog's limit of entries per request (DD_MAX_BATCH_SIZE).
	maxBatchSize = 1000
	// maxPayloadBytes keeps a request under Datadog's 5MB uncompressed limit (DD_MAX_PAYLOAD_SIZE_BYTES).
	maxPayloadBytes = 4_000_000
	// maxFieldLength is where messages, response and error_str are truncated (the intake takes 1MB
	// per entry).
	maxFieldLength  = 10_000
	truncatedSuffix = "...truncated by litellm, this logger does not support large content"
	requestTimeout  = 600 * time.Second
)

// Entry is one log entry of the intake (DatadogPayload).
type Entry struct {
	DDSource string `json:"ddsource"`
	DDTags   string `json:"ddtags"`
	Hostname string `json:"hostname"`
	Message  string `json:"message"`
	Service  string `json:"service"`
	Status   string `json:"status"`
}

// DataDogLogger is the datadog callback.
type DataDogLogger struct {
	url    string
	shown  redact.Endpoint // url in the log
	apiKey string
	client *http.Client
	logger *slog.Logger
	batch  *batch.Batcher[Entry]
}

// New builds the callback from the environment; the settings are not used, as in LiteLLM.
func New(_ callback.Settings, logger *slog.Logger) (*DataDogLogger, error) {
	apiKey := os.Getenv("DD_API_KEY")
	if os.Getenv("LITELLM_DD_AGENT_HOST") == "" {
		if apiKey == "" {
			return nil, errors.New("datadog: DD_API_KEY is not set")
		}
		if os.Getenv("DD_SITE") == "" {
			return nil, errors.New("datadog: DD_SITE is not set")
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	intake := IntakeURL()
	l := &DataDogLogger{
		url:    intake,
		shown:  redact.New(intake, apiKey),
		apiKey: apiKey,
		client: &http.Client{Timeout: requestTimeout, CheckRedirect: redirect.WithoutHeaders},
		logger: logger.With("callback", Name),
	}
	l.batch = batch.New(l.send, batch.Options{Size: batchSize()})
	return l, nil
}

// IntakeURL is where the logs go: DD_BASE_URL, else the agent at LITELLM_DD_AGENT_HOST, else the
// intake of DD_SITE.
func IntakeURL() string {
	if base := os.Getenv("DD_BASE_URL"); base != "" {
		return base + "/api/v2/logs"
	}
	if host := os.Getenv("LITELLM_DD_AGENT_HOST"); host != "" {
		return fmt.Sprintf("http://%s:%s/api/v2/logs", host, cmp.Or(os.Getenv("LITELLM_DD_AGENT_PORT"), "10518"))
	}
	return "https://http-intake.logs." + os.Getenv("DD_SITE") + "/api/v2/logs"
}

func batchSize() int {
	n, err := strconv.Atoi(os.Getenv("DD_BATCH_SIZE"))
	if err != nil {
		return maxBatchSize
	}
	return max(1, min(n, maxBatchSize))
}

// LogSuccessEvent queues the payload of a successful call.
func (l *DataDogLogger) LogSuccessEvent(ctx context.Context, ev *callback.LogEvent) error {
	return l.add(ctx, ev)
}

// LogFailureEvent queues the payload of a failed call.
func (l *DataDogLogger) LogFailureEvent(ctx context.Context, ev *callback.LogEvent) error {
	return l.add(ctx, ev)
}

func (l *DataDogLogger) add(ctx context.Context, ev *callback.LogEvent) error {
	if ev.Payload == nil {
		return errors.New("datadog: standard logging payload missing")
	}
	e, err := newEntry(ev.Payload)
	if err != nil {
		return err
	}
	l.batch.Add(ctx, e)
	return nil
}

// Flush sends what is queued.
func (l *DataDogLogger) Flush(ctx context.Context) { l.batch.Flush(ctx) }

// Close sends what is queued.
func (l *DataDogLogger) Close(ctx context.Context) error { return l.batch.Close(ctx) }

func newEntry(p *callback.StandardLoggingPayload) (Entry, error) {
	msg, err := truncatedJSON(p)
	if err != nil {
		return Entry{}, fmt.Errorf("datadog: %w", err)
	}
	status := "info"
	if p.Status == callback.StatusFailure {
		status = "error"
	}
	return Entry{
		DDSource: cmp.Or(os.Getenv("DD_SOURCE"), "litellm"),
		DDTags:   strings.Join(Tags(p), ","),
		Hostname: os.Getenv("HOSTNAME"),
		Message:  msg,
		Service:  service(),
		Status:   status,
	}, nil
}

func service() string { return cmp.Or(os.Getenv("DD_SERVICE"), "litellm-server") }

// truncatedJSON is the payload as JSON with messages, response and error_str cut to 10,000
// characters when longer (LiteLLM's truncate_standard_logging_payload_content). The payload, shared
// by every callback, is not modified. A field is measured as its JSON text (LiteLLM measures its
// Python str()). Values nested more than 100 levels deep are cut as safe_dumps cuts them.
func truncatedJSON(p *callback.StandardLoggingPayload) (string, error) {
	b, err := safejson.Dump(p)
	if err != nil {
		return "", err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return "", err
	}
	changed := false
	for _, k := range []string{"error_str", "messages", "response"} {
		raw, ok := m[k]
		if !ok || bytes.Equal(raw, []byte("null")) {
			continue
		}
		text := string(raw)
		var s string
		if json.Unmarshal(raw, &s) == nil {
			text = s
		}
		if utf8.RuneCountInString(text) <= maxFieldLength {
			continue
		}
		cut, err := json.Marshal(string([]rune(text)[:maxFieldLength]) + truncatedSuffix)
		if err != nil {
			return "", err
		}
		m[k] = cut
		changed = true
	}
	if !changed {
		return string(b), nil
	}
	out, err := json.Marshal(m)
	return string(out), err
}

var underscores = regexp.MustCompile(`_+`)

// normalizeTag lowercases a tag value and replaces what Datadog does not take with "_".
func normalizeTag(v string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(v) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-:./", r) {
			sb.WriteRune(r)
		} else {
			sb.WriteRune('_')
		}
	}
	return strings.Trim(underscores.ReplaceAllString(sb.String(), "_"), "_")
}

// Tags are the ddtags of a payload (LiteLLM's get_datadog_tags): env, service, version, HOSTNAME
// and POD_NAME, a request_tag per request tag, the team, then DD_TAGS entries whose key is not
// tagged already.
func Tags(p *callback.StandardLoggingPayload) []string {
	tags := []string{
		"env:" + cmp.Or(os.Getenv("DD_ENV"), "unknown"),
		"service:" + service(),
		"version:" + cmp.Or(os.Getenv("DD_VERSION"), "unknown"),
		"HOSTNAME:" + os.Getenv("HOSTNAME"),
		"POD_NAME:" + cmp.Or(os.Getenv("POD_NAME"), "unknown"),
	}
	if p != nil {
		for _, t := range p.RequestTags {
			tags = append(tags, "request_tag:"+normalizeTag(t))
		}
		// LiteLLM tags the team alias first; keys carry a team id only (teams are not stored).
		if team := p.Metadata.KeyTeamID; team != "" {
			tags = append(tags, "team:"+normalizeTag(string(team)))
		}
	}
	tagged := map[string]bool{}
	for _, t := range tags {
		k, _, _ := strings.Cut(t, ":")
		tagged[k] = true
	}
	dd := os.Getenv("DD_TAGS")
	var raw []string
	if strings.Contains(dd, ",") {
		raw = strings.Split(dd, ",")
	} else {
		raw = strings.Fields(dd)
	}
	for _, t := range raw {
		t = strings.TrimSpace(t)
		if k, _, _ := strings.Cut(t, ":"); t != "" && !tagged[k] {
			tags = append(tags, t)
		}
	}
	return tags
}

// send delivers a batch and returns what to retry on the next flush.
func (l *DataDogLogger) send(ctx context.Context, entries []Entry) []Entry {
	return l.sendSplit(ctx, entries)
}

// sendSplit halves a batch that is over Datadog's limits, or that the intake rejects with a 413
// (an entry alone that still gets a 413 is dropped). On any other failure the batch is kept for
// the next flush. It returns the entries that were not delivered.
func (l *DataDogLogger) sendSplit(ctx context.Context, entries []Entry) []Entry {
	if len(entries) == 0 {
		return nil
	}
	body, err := json.Marshal(entries)
	if err != nil {
		l.logger.Error("dropping entries that cannot be serialized", "error", err)
		return nil
	}
	halve := func() []Entry {
		mid := len(entries) / 2
		if left := l.sendSplit(ctx, entries[:mid]); len(left) > 0 {
			return append(left, entries[mid:]...)
		}
		return l.sendSplit(ctx, entries[mid:])
	}
	if len(entries) > 1 && (len(entries) > maxBatchSize || len(body) > maxPayloadBytes) {
		return halve()
	}
	code, detail, err := l.post(ctx, body)
	switch {
	case err != nil:
		l.logger.Error("sending batch failed, will retry", "entries", len(entries), "error", l.shown.Error(err))
		return entries
	case code == http.StatusRequestEntityTooLarge && len(entries) == 1:
		l.logger.Error("dropping an entry larger than the intake takes (413)")
		return nil
	case code == http.StatusRequestEntityTooLarge:
		return halve()
	case code != http.StatusAccepted:
		l.logger.Error("intake error, will retry", "status", code, "entries", len(entries), "detail", detail)
		return entries
	}
	return nil
}

func (l *DataDogLogger) post(ctx context.Context, body []byte) (int, string, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(body); err != nil {
		return 0, "", err
	}
	if err := zw.Close(); err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url, &buf)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/json")
	if l.apiKey != "" {
		req.Header.Set("DD-API-KEY", l.apiKey)
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, l.shown.Answer(resp.Body), nil
}
