package upstream

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// ModelInfoTimeout is the timeout of LiteLLM's module_level_client, which get_model_info asks a
// provider's server with: httpx's Timeout of litellm.request_timeout.
type ModelInfoTimeout struct {
	// Connect bounds the connection to the server, Read each wait for its answer or a read of it.
	Connect, Read time.Duration
	// Err is what httpx raises for a timeout it cannot wait (0 or less, or past what Python's clock
	// holds): every request fails.
	Err error
}

// DefaultModelInfoTimeout is httpx's Timeout of a request_timeout that is not a number
// (_DEFAULT_TIMEOUT: COMPLETION_HTTP_FALLBACK_SECONDS, connecting in
// HTTP_HANDLER_CONNECT_TIMEOUT_SECONDS).
var DefaultModelInfoTimeout = ModelInfoTimeout{Connect: 5 * time.Second, Read: 600 * time.Second}

// errTimeoutValue is what httpx raises for a timeout it cannot wait.
var errTimeoutValue = errors.New("timeout value out of range")

// ModelInfoTimeoutOf is httpx.Timeout(seconds) of a number request_timeout: every phase bounded by
// it.
func ModelInfoTimeoutOf(seconds float64) ModelInfoTimeout {
	// 0 fails to connect at once; a negative or NaN value raises ValueError, one past PyTime_t's
	// nanoseconds OverflowError
	if !(seconds > 0) || seconds*1e9 >= math.MaxInt64 {
		return ModelInfoTimeout{Err: fmt.Errorf("%w: %v", errTimeoutValue, seconds)}
	}
	d := time.Duration(seconds * float64(time.Second))
	return ModelInfoTimeout{Connect: d, Read: d}
}

// ModelInfoClient sends what get_model_info asks a provider's server as LiteLLM's
// module_level_client (an HTTPHandler over httpx) does: the URL read as httpx reads it, a GET's
// query written again as HTTPHandler.get writes it, a URL's credentials sent as basic auth,
// redirects followed as httpx follows them (20 at most), the body decoded of gzip or deflate. Unlike
// httpx, which reads on for as long as bytes keep coming, it gives a lookup the read timeout as a
// whole and reads maxModelInfoBytes of a body, so that a server cannot hold the proxy or fill its
// memory: what is over is an answer that could not be read.
type ModelInfoClient struct {
	client  *http.Client
	timeout ModelInfoTimeout
}

var _ cost.ServerClient = (*ModelInfoClient)(nil)

// NewModelInfoClient is a ModelInfoClient that reaches servers through transport.
func NewModelInfoClient(transport http.RoundTripper, timeout ModelInfoTimeout) *ModelInfoClient {
	return &ModelInfoClient{
		client: &http.Client{
			Transport: transport,
			// redirects are followed as httpx follows them (send)
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		timeout: timeout,
	}
}

// maxModelInfoBytes bounds a body of a model info server, as it is sent and as it decodes: a model's
// info is a few KiB.
const maxModelInfoBytes = 4 << 20

// errModelInfoTooLarge is a body over maxModelInfoBytes.
var errModelInfoTooLarge = fmt.Errorf("the answer is over %d bytes", maxModelInfoBytes)

// readBounded reads r to its end, which may be maxModelInfoBytes away.
func readBounded(r io.Reader) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, maxModelInfoBytes+1))
	if len(out) > maxModelInfoBytes {
		return nil, errModelInfoTooLarge
	}
	return out, err
}

// maxRedirects is httpx's DEFAULT_MAX_REDIRECTS.
const maxRedirects = 20

// httpxAcceptEncoding is the Accept-Encoding httpx sends without brotli and zstandard installed,
// as LiteLLM's image has neither.
const httpxAcceptEncoding = "gzip, deflate"

// Send sends req and reads its answer. An error is a request httpx would not send (its URL or
// header invalid), a server it could not reach or that did not answer in time, too many
// redirects, or a body it could not read or decode, a redirect's included.
func (c *ModelInfoClient) Send(ctx context.Context, req cost.ServerRequest) (cost.ServerResponse, error) {
	if c.timeout.Err != nil {
		return cost.ServerResponse{}, c.timeout.Err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout.Read)
	defer cancel()
	u, err := parseHTTPXURL(req.URL)
	if err != nil {
		return cost.ServerResponse{}, err
	}
	if req.Method == http.MethodGet {
		u = u.withQuery(getQuery(req.URL))
	}
	header := http.Header{}
	for k, vs := range req.Header {
		header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	header.Set("Accept", "*/*")
	header.Set("Accept-Encoding", httpxAcceptEncoding)
	// a URL's credentials are httpx's BasicAuth of the request, over any Authorization header
	if user, pass := u.credentials(); user != "" || pass != "" {
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	}
	method, body, host := req.Method, req.Body, u.netloc()
	for redirects := 0; ; redirects++ {
		if redirects > maxRedirects {
			return cost.ServerResponse{}, errors.New("exceeded maximum allowed redirects")
		}
		resp, err := c.sendOnce(ctx, method, u, host, header, body)
		if err != nil {
			return cost.ServerResponse{}, err
		}
		location := resp.Header.Values("Location")
		if !isRedirect(resp.StatusCode) || len(location) == 0 {
			return resp.read()
		}
		// _build_redirect_request
		next, err := redirectURL(u, strings.Join(location, ", "))
		if err != nil {
			resp.close()
			return cost.ServerResponse{}, err
		}
		if _, err := resp.read(); err != nil {
			return cost.ServerResponse{}, err
		}
		nextMethod := redirectMethod(method, resp.StatusCode)
		if !sameOrigin(next, u) {
			if !httpsUpgrade(u, next) {
				header.Del("Authorization")
			}
			host = next.netloc()
		}
		if nextMethod != method && nextMethod == http.MethodGet {
			body = nil
		}
		header.Del("Cookie")
		method, u = nextMethod, next
	}
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// redirectMethod is httpx's _redirect_method.
func redirectMethod(method string, status int) string {
	switch {
	case status == http.StatusSeeOther && method != http.MethodHead,
		status == http.StatusFound && method != http.MethodHead,
		status == http.StatusMovedPermanently && method == http.MethodPost:
		return http.MethodGet
	}
	return method
}

// redirectURL is httpx's _redirect_url: the Location read as a URL, given the request's host when
// it has a scheme and none, resolved against the request's URL when it is relative.
func redirectURL(from httpxURL, location string) (httpxURL, error) {
	to, err := parseHTTPXURL(location)
	if err != nil {
		return httpxURL{}, fmt.Errorf("invalid URL in location header: %w", err)
	}
	if to.scheme != "" && to.host == "" {
		to.host = from.host
	}
	// a URL without a scheme or a host is relative: URL.join (urljoin) resolves it
	if to.scheme == "" || to.host == "" {
		base, err := url.Parse(from.String())
		if err != nil {
			return httpxURL{}, err
		}
		ref, err := url.Parse(to.String())
		if err != nil {
			return httpxURL{}, err
		}
		if to, err = parseHTTPXURL(base.ResolveReference(ref).String()); err != nil {
			return httpxURL{}, err
		}
	}
	return to, nil
}

func sameOrigin(a, b httpxURL) bool {
	return a.scheme == b.scheme && a.host == b.host && a.portOrDefault() == b.portOrDefault()
}

// httpsUpgrade is httpx's _is_https_redirect.
func httpsUpgrade(from, to httpxURL) bool {
	return from.host == to.host && from.scheme == "http" && from.portOrDefault() == 80 &&
		to.scheme == "https" && to.portOrDefault() == 443
}

// answer is a response whose body is read under the read timeout.
type answer struct {
	*http.Response
	phase *phaseTimer
}

func (a answer) close() {
	a.phase.stop()
	_ = a.Body.Close()
}

// read is the response with its body read and decoded (httpx's Response.read).
func (a answer) read() (cost.ServerResponse, error) {
	defer a.close()
	raw, err := readBounded(phaseReader{a.Body, a.phase})
	if err != nil {
		if a.phase.expired() {
			return cost.ServerResponse{}, fmt.Errorf("read timed out: %w", context.DeadlineExceeded)
		}
		return cost.ServerResponse{}, err
	}
	body, err := decodeContent(raw, a.Header.Values("Content-Encoding"))
	if err != nil {
		return cost.ServerResponse{}, err
	}
	return cost.ServerResponse{StatusCode: a.StatusCode, Body: body}, nil
}

// sendOnce sends one request: connecting bounded by the connect timeout, then each wait by the
// read timeout.
func (c *ModelInfoClient) sendOnce(ctx context.Context, method string, u httpxURL, host string, header http.Header, body []byte) (answer, error) {
	if err := validHeaders(header); err != nil {
		return answer{}, err
	}
	if u.scheme != "http" && u.scheme != "https" {
		return answer{}, fmt.Errorf("request URL has an unsupported protocol %q", u.scheme)
	}
	if u.host == "" {
		return answer{}, errors.New("request URL is missing a host")
	}
	target, err := requestURL(u)
	if err != nil {
		return answer{}, err
	}
	phase := newPhaseTimer(c.timeout.Connect)
	ctx, cancel := context.WithCancel(ctx)
	phase.cancel = cancel
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:      func(httptrace.GotConnInfo) { phase.reset(c.timeout.Read) },
		WroteRequest: func(httptrace.WroteRequestInfo) { phase.reset(c.timeout.Read) },
	})
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, "http://placeholder/", reader)
	if err != nil {
		phase.stop()
		return answer{}, err
	}
	httpReq.URL = target
	httpReq.Host = host
	httpReq.Header = header.Clone()
	resp, err := c.client.Do(httpReq)
	if err != nil {
		phase.stop()
		if phase.expired() {
			return answer{}, fmt.Errorf("timed out: %w", context.DeadlineExceeded)
		}
		return answer{}, err
	}
	// the body's reads are bounded one at a time
	phase.pause()
	return answer{Response: resp, phase: phase}, nil
}

// requestURL is the URL the request is sent to: u's raw path as its request target.
func requestURL(u httpxURL) (*url.URL, error) {
	out := &url.URL{Scheme: u.scheme, Host: u.netloc()}
	path, query, hasQuery := strings.Cut(u.rawPath(), "?")
	unescaped, err := url.PathUnescape(path)
	if err != nil {
		// a % that is no escape: sent as it is
		out.Opaque = path
	} else {
		out.Path, out.RawPath = unescaped, path
		if out.EscapedPath() != path {
			out.Path, out.RawPath = "", ""
			out.Opaque = path
		}
	}
	if out.Opaque != "" && strings.HasPrefix(out.Opaque, "//") {
		return nil, fmt.Errorf("request target %q cannot be sent", path)
	}
	out.RawQuery, out.ForceQuery = query, hasQuery && query == ""
	return out, nil
}

// validHeaders is what httpx and h11 accept of the headers: values of ASCII, without NUL, CR, LF,
// FF or VT, and without surrounding spaces or tabs.
func validHeaders(h http.Header) error {
	for k, vs := range h {
		for _, v := range vs {
			if !isASCII(v) {
				return fmt.Errorf("header %s: 'ascii' codec can't encode its value", k)
			}
			if strings.ContainsAny(v, "\x00\r\n\f\v") || strings.TrimLeft(v, " \t") != v || strings.TrimRight(v, " \t") != v {
				return fmt.Errorf("illegal header value of %s", k)
			}
		}
	}
	return nil
}

// decodeContent is the body decoded of its Content-Encoding as httpx decodes it: gzip and deflate
// (the encodings applied in turn undone in reverse), identity and those it does not know left as
// they are.
func decodeContent(body []byte, encodings []string) ([]byte, error) {
	var steps []string
	for _, v := range encodings {
		for e := range strings.SplitSeq(v, ",") {
			switch e = strings.ToLower(strings.TrimSpace(e)); e {
			case "gzip", "deflate":
				steps = append(steps, e)
			}
		}
	}
	for _, step := range slices.Backward(steps) {
		var err error
		if step == "gzip" {
			body, err = gunzip(body)
		} else {
			body, err = inflate(body)
		}
		if err != nil {
			return nil, fmt.Errorf("decoding %s: %w", step, err)
		}
	}
	return body, nil
}

// gunzip is zlib's decompressobj(MAX_WBITS|16) of body: its first member, what a body cut short
// holds decoded, what follows the member ignored.
func gunzip(body []byte) ([]byte, error) {
	// zlib checks the header a byte at a time: a short one is wrong as far as it goes
	switch {
	case len(body) > 0 && body[0] != 0x1f, len(body) > 1 && body[1] != 0x8b:
		return nil, gzip.ErrHeader
	case len(body) > 2 && body[2] != 8:
		return nil, errors.New("unknown compression method")
	case len(body) > 3 && body[3]&0xe0 != 0:
		return nil, errors.New("unknown header flags set")
	case len(body) < 10:
		return nil, nil
	}
	r, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	r.Multistream(false)
	return readTruncated(r)
}

// inflate is httpx's DeflateDecoder: zlib's decompressobj of body, else (its header wrong) of body
// as raw deflate.
func inflate(body []byte) ([]byte, error) {
	if len(body) < 2 {
		return nil, nil
	}
	// the first chunk read is retried as raw deflate whatever zlib fails at: a model's info is one
	// chunk
	r, err := zlib.NewReader(bytes.NewReader(body))
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, nil
	}
	if err == nil {
		out, err := readTruncated(r)
		if err == nil || errors.Is(err, errModelInfoTooLarge) {
			return out, err
		}
	}
	return readTruncated(flate.NewReader(bytes.NewReader(body)))
}

// readTruncated reads r to its end, or as far as a body cut short goes.
func readTruncated(r io.Reader) ([]byte, error) {
	out, err := readBounded(r)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return out, nil
	}
	return out, err
}

// phaseTimer cancels a request when its current phase (connecting, then each wait for the server)
// runs past its timeout.
type phaseTimer struct {
	mu      sync.Mutex
	timer   *time.Timer
	fired   bool
	stopped bool
	cancel  context.CancelFunc
	read    time.Duration
}

func newPhaseTimer(d time.Duration) *phaseTimer {
	p := &phaseTimer{}
	p.timer = time.AfterFunc(d, p.fire)
	return p
}

func (p *phaseTimer) fire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	p.fired = true
	if p.cancel != nil {
		p.cancel()
	}
}

func (p *phaseTimer) reset(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.read = d
	if !p.fired && !p.stopped {
		p.timer.Reset(d)
	}
}

func (p *phaseTimer) pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.timer.Stop()
}

func (p *phaseTimer) resume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.fired && !p.stopped {
		p.timer.Reset(p.read)
	}
}

func (p *phaseTimer) expired() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fired
}

func (p *phaseTimer) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	p.timer.Stop()
	if p.cancel != nil {
		p.cancel()
	}
}

// phaseReader reads a body with each read bounded by the read timeout.
type phaseReader struct {
	r     io.Reader
	phase *phaseTimer
}

func (r phaseReader) Read(b []byte) (int, error) {
	r.phase.resume()
	n, err := r.r.Read(b)
	r.phase.pause()
	return n, err
}
