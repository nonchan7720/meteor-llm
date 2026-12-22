package upstream_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

// modelInfoGolden is testdata/modelinfo_golden.json, written by LiteLLM (testdata/gen/modelinfo.py).
type modelInfoGolden struct {
	Cases []struct {
		Model   string            `json:"model"`
		Env     map[string]string `json:"env"`
		Replies []struct {
			Status  int               `json:"status"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		} `json:"replies"`
		Requests []goldenRequest `json:"requests"`
		Result   map[string]any  `json:"result"`
	} `json:"cases"`
}

type goldenRequest struct {
	Method  string            `json:"method"`
	Target  string            `json:"target"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// goldenHeaders are the request headers the golden records.
var goldenHeaders = []string{"authorization", "content-type", "content-length", "accept", "accept-encoding"}

// refusingDefaults is a transport on which the default servers (localhost:11434, localhost:8000)
// refuse to connect, as nothing listens there where the golden was written.
type refusingDefaults struct{}

func (refusingDefaults) RoundTrip(r *http.Request) (*http.Response, error) {
	switch r.URL.Host {
	case "localhost:11434", "localhost:8000":
		return nil, errors.New("connection refused")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestModelInfoGolden(t *testing.T) {
	b, err := os.ReadFile("testdata/modelinfo_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden modelInfoGolden
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Cases) == 0 {
		t.Fatal("testdata/modelinfo_golden.json has no cases")
	}
	var (
		mu      sync.Mutex
		replies []func(http.ResponseWriter)
		got     []goldenRequest
	)
	// a server of its own: Go's refuses a target that is not a valid URL (a % that is no escape),
	// which httpx sends as it is
	srv := newRawServer(t, func(r rawRequest) func(http.ResponseWriter) {
		h := map[string]string{}
		for _, k := range append([]string{"host"}, goldenHeaders...) {
			if v := r.header.Get(k); v != "" {
				h[k] = v
			}
		}
		mu.Lock()
		defer mu.Unlock()
		got = append(got, goldenRequest{Method: r.method, Target: r.target, Headers: h, Body: string(r.body)})
		reply := func(w http.ResponseWriter) { w.WriteHeader(http.StatusTeapot) }
		if len(replies) > 0 {
			reply, replies = replies[0], replies[1:]
		}
		return reply
	})
	defer srv.Close()
	hostport := strings.TrimPrefix(srv.URL, "http://")
	port := hostport[strings.LastIndex(hostport, ":")+1:]
	fill := strings.NewReplacer("{server}", srv.URL, "{hostport}", hostport, "{port}", port)
	unfill := strings.NewReplacer(srv.URL, "{server}", hostport, "{hostport}", "localhost:"+port, "localhost:{port}")

	for _, c := range golden.Cases {
		t.Run(c.Model, func(t *testing.T) {
			for _, name := range []string{config.EnvOllamaAPIBase, config.EnvOllamaAPIKey, config.EnvLemonadeAPIBase, config.EnvLemonadeAPIKey, config.EnvRequestTimeout} {
				t.Setenv(name, "")
				_ = os.Unsetenv(name)
			}
			for k, v := range c.Env {
				t.Setenv(k, fill.Replace(v))
			}
			mu.Lock()
			replies, got = nil, nil
			for _, r := range c.Replies {
				body, err := base64.StdEncoding.DecodeString(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				replies = append(replies, func(w http.ResponseWriter) {
					for k, v := range r.Headers {
						w.Header().Set(k, fill.Replace(v))
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					w.WriteHeader(r.Status)
					_, _ = w.Write(body)
				})
			}
			mu.Unlock()
			settings, timeout := (&config.Config{}).ModelInfoServers()
			catalog := cost.DefaultCatalog().WithServers(upstream.NewModelInfoClient(refusingDefaults{}, timeout), settings)
			info, ok := catalog.Lookup(c.Model)

			mu.Lock()
			requests := got
			mu.Unlock()
			for i := range requests {
				requests[i].Target = unfill.Replace(requests[i].Target)
				for k, v := range requests[i].Headers {
					requests[i].Headers[k] = unfill.Replace(v)
				}
			}
			if len(requests) != len(c.Requests) || len(requests) > 0 && !reflect.DeepEqual(requests, c.Requests) {
				t.Errorf("requests\n got  %+v\n want %+v", requests, c.Requests)
			}
			var result map[string]any
			if ok {
				result = map[string]any{
					"key": info.Key, "mode": info.Mode, "litellm_provider": info.Provider,
					"max_input_tokens": encodeValue(info.MaxInputTokens), "max_output_tokens": encodeValue(info.MaxOutputTokens),
					"listed_input": listed(info.MaxInputTokens), "listed_output": listed(info.MaxOutputTokens),
				}
				// round-trip, as the golden is read
				b, _ := json.Marshal(result)
				result = nil
				_ = json.Unmarshal(b, &result)
			}
			if !reflect.DeepEqual(result, c.Result) {
				t.Errorf("info\n got  %v\n want %v", result, c.Result)
			}
		})
	}
}

// encodeValue is a value of the info as the golden writes it.
func encodeValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case bool:
		return map[string]any{"bool": x}
	case *big.Int:
		return map[string]any{"int": x.String()}
	case float64:
		return map[string]any{"float": pyFloatRepr(x)}
	case string:
		return map[string]any{"str": x}
	case []any:
		return map[string]any{"other": "list"}
	}
	return map[string]any{"other": "dict"}
}

func listed(v any) any {
	if n := cost.PythonTokenLimit(v); n != nil {
		return n.String()
	}
	return nil
}

// pyFloatRepr is Python's repr of a float.
func pyFloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, exp, _ := strings.Cut(e, "e")
	x, _ := strconv.Atoi(exp)
	if x < -4 || x >= 16 {
		return fmt.Sprintf("%se%s%02d", mant, exp[:1], abs(x))
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// TestModelInfoTimeout: a server that does not answer within the timeout is one that failed, and
// a timeout httpx cannot wait fails every request.
func TestModelInfoTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	req := cost.ServerRequest{Method: http.MethodGet, URL: srv.URL + "/models/x"}
	if _, err := upstream.NewModelInfoClient(http.DefaultTransport, upstream.ModelInfoTimeoutOf(0.1)).Send(context.Background(), req); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a slow server: %v, want a timeout", err)
	}
	if resp, err := upstream.NewModelInfoClient(http.DefaultTransport, upstream.ModelInfoTimeoutOf(2)).Send(context.Background(), req); err != nil || string(resp.Body) != "{}" {
		t.Errorf("in time: %v %q", err, resp.Body)
	}
	for _, s := range []float64{0, -1, math.NaN(), math.Inf(1), 1e10} {
		if _, err := upstream.NewModelInfoClient(http.DefaultTransport, upstream.ModelInfoTimeoutOf(s)).Send(context.Background(), req); err == nil {
			t.Errorf("timeout %v: sent", s)
		}
	}
}

// TestModelInfoBounded: a body over the bound, as it is sent or as it decodes, the answer's or a
// redirect's, is one that could not be read.
func TestModelInfoBounded(t *testing.T) {
	const bound = 4 << 20
	gzipped := func(body []byte) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write(body)
		_ = w.Close()
		return b.Bytes()
	}
	deflated := func(n int) []byte {
		var b bytes.Buffer
		w := zlib.NewWriter(&b)
		_, _ = w.Write(make([]byte, n))
		_ = w.Close()
		return b.Bytes()
	}
	for _, c := range []struct {
		name, encoding, location string
		body                     []byte
		size                     int
	}{
		{name: "plain", body: make([]byte, bound), size: bound},
		{name: "gzip", encoding: "gzip", body: gzipped(make([]byte, bound)), size: bound},
		{name: "deflate", encoding: "deflate", body: deflated(bound), size: bound},
		{name: "redirect", location: "/end", body: make([]byte, bound), size: 2},
		{name: "plain over", body: make([]byte, bound+1), size: -1},
		{name: "gzip over", encoding: "gzip", body: gzipped(make([]byte, bound+1)), size: -1},
		{name: "deflate over", encoding: "deflate", body: deflated(bound + 1), size: -1},
		{name: "gzip twice over", encoding: "gzip, gzip", body: gzipped(gzipped(make([]byte, bound+1))), size: -1},
		{name: "redirect over", location: "/end", body: make([]byte, bound+1), size: -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/end" {
					_, _ = io.WriteString(w, "{}")
					return
				}
				if c.encoding != "" {
					w.Header().Set("Content-Encoding", c.encoding)
				}
				if c.location != "" {
					w.Header().Set("Location", c.location)
					w.WriteHeader(http.StatusFound)
				}
				_, _ = w.Write(c.body)
			}))
			defer srv.Close()
			resp, err := upstream.NewModelInfoClient(http.DefaultTransport, upstream.ModelInfoTimeoutOf(30)).
				Send(context.Background(), cost.ServerRequest{Method: http.MethodGet, URL: srv.URL + "/start"})
			if c.size < 0 {
				if err == nil {
					t.Errorf("read %d bytes, want an error", len(resp.Body))
				}
				return
			}
			if err != nil || len(resp.Body) != c.size {
				t.Errorf("%v, %d bytes, want %d", err, len(resp.Body), c.size)
			}
		})
	}
}

// TestModelInfoDeadline: the timeout holds for the lookup as a whole, however often the server sends
// something meanwhile.
func TestModelInfoDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		if n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/redirect/")); err == nil {
			<-tick.C
			w.Header().Set("Location", "/redirect/"+strconv.Itoa(n+1))
			w.WriteHeader(http.StatusFound)
			return
		}
		for range 40 {
			_, _ = io.WriteString(w, " ")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-tick.C:
			}
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	for _, path := range []string{"/drip", "/redirect/0"} {
		_, err := upstream.NewModelInfoClient(http.DefaultTransport, upstream.ModelInfoTimeoutOf(0.5)).
			Send(context.Background(), cost.ServerRequest{Method: http.MethodGet, URL: srv.URL + path})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want the deadline", path, err)
		}
	}
}

type rawRequest struct {
	method, target string
	header         http.Header
	body           []byte
}

type rawServer struct {
	URL string
	ln  net.Listener
}

func (s *rawServer) Close() { _ = s.ln.Close() }

// newRawServer serves HTTP/1.1 requests read as they are sent, each answered by what handle
// returns.
func newRawServer(t *testing.T, handle func(rawRequest) func(http.ResponseWriter)) *rawServer {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveRaw(conn, handle)
		}
	}()
	return &rawServer{URL: "http://" + ln.Addr().String(), ln: ln}
}

func serveRaw(conn net.Conn, handle func(rawRequest) func(http.ResponseWriter)) {
	defer func() { _ = conn.Close() }()
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		parts := strings.SplitN(strings.TrimRight(line, "\r\n"), " ", 3)
		if len(parts) != 3 {
			return
		}
		header, err := textproto.NewReader(br).ReadMIMEHeader()
		if err != nil {
			return
		}
		r := rawRequest{method: parts[0], target: parts[1], header: http.Header(header)}
		if n, _ := strconv.Atoi(header.Get("Content-Length")); n > 0 {
			r.body = make([]byte, n)
			if _, err := io.ReadFull(br, r.body); err != nil {
				return
			}
		}
		rec := httptest.NewRecorder()
		handle(r)(rec)
		resp := rec.Result()
		resp.ContentLength = int64(rec.Body.Len())
		if err := resp.Write(conn); err != nil {
			return
		}
	}
}
