// Package genericapi is LiteLLM's generic_api callback (GenericAPILogger): it POSTs the
// StandardLoggingPayload of each call, in batches, to an HTTP endpoint.
//
// The plain `generic_api` callback takes its endpoint from GENERIC_LOGGER_ENDPOINT; an entry of
// callback_settings with `callback_type: generic_api` defines one under its own name with its
// endpoint, headers, event_types, log_format, max_retries, retry_delay and timeout.
package genericapi

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/batch"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/safejson"
	"github.com/nonchan7720/meteor-llm/pkg/shared/safego"
)

// Name is the callback name, and the callback_type of a named generic_api callback.
const Name = "generic_api"

// The event types a callback can be limited to.
const (
	EventSuccess = "llm_api_success"
	EventFailure = "llm_api_failure"
)

// The log formats.
const (
	FormatJSONArray = "json_array"
	FormatNDJSON    = "ndjson"
	FormatSingle    = "single"
)

// GenericLoggerHeadersKey is the settings key that carries litellm_settings.generic_logger_headers.
const GenericLoggerHeadersKey = "generic_logger_headers"

const defaultTimeout = 600 * time.Second

type settings struct {
	Endpoint             string            `json:"endpoint"`
	Headers              map[string]string `json:"headers"`
	GenericLoggerHeaders map[string]string `json:"generic_logger_headers"`
	EventTypes           []string          `json:"event_types"`
	LogFormat            string            `json:"log_format"`
	MaxRetries           callback.Number   `json:"max_retries"`
	RetryDelay           callback.Number   `json:"retry_delay"`
	Timeout              callback.Number   `json:"timeout"`
}

// GenericAPILogger is the generic_api callback.
type GenericAPILogger struct {
	endpoint   string
	headers    map[string]string
	eventTypes []string
	format     string
	maxRetries int
	retryDelay time.Duration
	client     *http.Client
	logger     *slog.Logger
	batch      *batch.Batcher[*callback.StandardLoggingPayload]
}

// New builds the callback from its settings.
func New(s callback.Settings, logger *slog.Logger) (*GenericAPILogger, error) {
	var cfg settings
	if err := s.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("generic_api: %w", err)
	}
	endpoint := cmp.Or(cfg.Endpoint, os.Getenv("GENERIC_LOGGER_ENDPOINT"))
	if endpoint == "" {
		return nil, errors.New("generic_api: endpoint not set, and GENERIC_LOGGER_ENDPOINT is not in the environment")
	}
	format := cmp.Or(cfg.LogFormat, FormatJSONArray)
	if !slices.Contains([]string{FormatJSONArray, FormatNDJSON, FormatSingle}, format) {
		return nil, fmt.Errorf("generic_api: invalid log_format %q (must be one of json_array, ndjson, single)", format)
	}
	for _, e := range cfg.EventTypes {
		if e != EventSuccess && e != EventFailure {
			return nil, fmt.Errorf("generic_api: invalid event type %q (must be %s or %s)", e, EventSuccess, EventFailure)
		}
	}
	timeout := defaultTimeout
	if cfg.Timeout.Set() && cfg.Timeout.Float() > 0 {
		timeout = time.Duration(cfg.Timeout.Float() * float64(time.Second))
	}
	if logger == nil {
		logger = slog.Default()
	}
	l := &GenericAPILogger{
		endpoint:   endpoint,
		headers:    resolveHeaders(cfg.GenericLoggerHeaders, cfg.Headers),
		eventTypes: cfg.EventTypes,
		format:     format,
		maxRetries: max(0, cfg.MaxRetries.Int()),
		retryDelay: time.Duration(max(0, cfg.RetryDelay.Float()) * float64(time.Second)),
		client:     &http.Client{Timeout: timeout},
		logger:     logger.With("callback", Name),
	}
	l.batch = batch.New(l.send, batch.Options{})
	return l, nil
}

// resolveHeaders layers the headers as LiteLLM does: Content-Type, then GENERIC_LOGGER_HEADERS
// ("k=v,k2=v2"), then litellm_settings.generic_logger_headers, then the callback's own headers.
func resolveHeaders(global, own map[string]string) map[string]string {
	h := map[string]string{"Content-Type": "application/json"}
	for item := range strings.SplitSeq(os.Getenv("GENERIC_LOGGER_HEADERS"), ",") {
		if k, v, ok := strings.Cut(item, "="); ok {
			h[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	maps.Copy(h, global)
	maps.Copy(h, own)
	return h
}

func (l *GenericAPILogger) accepts(event string) bool {
	return l.eventTypes == nil || slices.Contains(l.eventTypes, event)
}

// LogSuccessEvent queues the payload of a successful call.
func (l *GenericAPILogger) LogSuccessEvent(ctx context.Context, ev *callback.LogEvent) error {
	if l.accepts(EventSuccess) && ev.Payload != nil {
		l.batch.Add(ctx, ev.Payload)
	}
	return nil
}

// LogFailureEvent queues the payload of a failed call.
func (l *GenericAPILogger) LogFailureEvent(ctx context.Context, ev *callback.LogEvent) error {
	if l.accepts(EventFailure) && ev.Payload != nil {
		l.batch.Add(ctx, ev.Payload)
	}
	return nil
}

// Close sends what is queued.
func (l *GenericAPILogger) Close(ctx context.Context) error {
	return l.batch.Close(ctx)
}

// send posts a batch. A batch that cannot be delivered is dropped, as in LiteLLM.
func (l *GenericAPILogger) send(ctx context.Context, items []*callback.StandardLoggingPayload) []*callback.StandardLoggingPayload {
	if l.format == FormatSingle {
		var wg sync.WaitGroup
		for i, p := range items {
			wg.Go(safego.Guarded(func() {
				b, err := safejson.Dump(p)
				if err == nil {
					err = l.post(ctx, b)
				}
				if err != nil {
					l.logger.Error("sending log failed", "index", i, "error", err)
				}
			}))
		}
		wg.Wait()
		return nil
	}
	var body []byte
	var err error
	if l.format == FormatNDJSON {
		lines := make([][]byte, 0, len(items))
		for _, p := range items {
			b, merr := safejson.Dump(p)
			if merr != nil {
				err = merr
				break
			}
			lines = append(lines, b)
		}
		body = bytes.Join(lines, []byte("\n"))
	} else {
		body, err = safejson.Dump(items)
	}
	if err == nil {
		err = l.post(ctx, body)
	}
	if err != nil {
		l.logger.Error("sending batch failed", "events", len(items), "error", err)
	}
	return nil
}

// statusError is a non-2xx response.
type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("status %d: %s", e.code, e.body)
}

// HTTPStatusCode is the response's.
func (e *statusError) HTTPStatusCode() int { return e.code }

// hostOf is the scheme and the host of endpoint: what else there is of it, a user, a path or a query, can be a
// credential.
func hostOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// post sends body, retrying max_retries times on a transport error or a 5xx with exponential
// backoff from retry_delay.
func (l *GenericAPILogger) post(ctx context.Context, body []byte) error {
	for attempt := 0; ; attempt++ {
		err := l.postOnce(ctx, body)
		if err == nil {
			return nil
		}
		se, isStatus := errors.AsType[*statusError](err)
		retryable := !isStatus || se.code >= 500
		if attempt >= l.maxRetries || !retryable {
			return err
		}
		l.logger.Warn("retrying", "endpoint", hostOf(l.endpoint), "error", err, "attempt", attempt+1, "attempts", l.maxRetries+1)
		if l.retryDelay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(l.retryDelay * time.Duration(1<<attempt)):
			}
		}
	}
}

func (l *GenericAPILogger) postOnce(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range l.headers {
		req.Header.Set(k, v)
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &statusError{code: resp.StatusCode, body: string(b)}
	}
	return nil
}
