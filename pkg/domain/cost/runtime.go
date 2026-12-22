package cost

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/shared/keylock"
)

// The providers whose server get_model_info asks for a model's info at lookup time
// (PROVIDERS_WITH_RUNTIME_MODEL_INFO_LOOKUPS, ProviderConfigManager.get_provider_model_info): ollama
// and ollama_chat (OllamaModelInfo, llms/ollama/common_utils.py), for a model the cost map does not
// have, and lemonade (LemonadeChatConfig, llms/lemonade/chat/transformation.py), for every model.
// The /v1/models listing asks with the model's name alone, so the server is the one the
// environment names, not a deployment's api_base, and the key is the environment's.

// ServerSettings are what get_model_info reads of the environment to ask a provider's server for
// a model's info, as get_secret_str reads a variable: its value, "" when it is unset, empty or a
// boolean ("true" or "false" in any case, which get_secret reads as a bool).
type ServerSettings struct {
	// OllamaAPIBase is OLLAMA_API_BASE, the Ollama server ("" for http://localhost:11434).
	OllamaAPIBase string
	// OllamaAPIBaseTrue is whether OLLAMA_API_BASE reads as True ("true" in any case), which
	// get_llm_provider refuses as the api_base of an ollama model: get_model_info infers no provider
	// of one.
	OllamaAPIBaseTrue bool
	// OllamaAPIKey is OLLAMA_API_KEY as OllamaModelInfo.get_api_key reads it first (os.environ, a
	// boolean included), the bearer token sent to the server ("" for none).
	OllamaAPIKey string
	// LemonadeAPIBase is LEMONADE_API_BASE, the Lemonade server's API ("" for
	// http://localhost:8000/api/v1).
	LemonadeAPIBase string
	// LemonadeAPIKey is LEMONADE_API_KEY, the bearer token sent to the server ("" or "lemonade" for
	// none).
	LemonadeAPIKey string
	// CacheSize is DEFAULT_MAX_LRU_CACHE_SIZE: how many lookups get_model_info keeps the answer
	// of, and how many failed server lookups it keeps.
	CacheSize int
}

// DefaultCacheSize is DEFAULT_MAX_LRU_CACHE_SIZE's default.
const DefaultCacheSize = 64

// ServerRequest is a request get_model_info sends a provider's server, with LiteLLM's
// module_level_client.
type ServerRequest struct {
	Method, URL string
	Header      http.Header
	Body        []byte
}

// ServerResponse is the server's answer, its body decoded of its content encoding.
type ServerResponse struct {
	StatusCode int
	Body       []byte
}

// ServerClient sends what get_model_info asks a provider's server. An error is an answer it could
// not get or read (the server unreachable, a timeout, a body that does not decode); an error
// status is a response.
type ServerClient interface {
	Send(ctx context.Context, req ServerRequest) (ServerResponse, error)
}

// failedLookupRetry is FAILED_MODEL_INFO_LOOKUP_RETRY_SECONDS: how long a failed server lookup's
// answer is kept before the server is asked again.
const failedLookupRetry = 60 * time.Second

// The JSON nesting Python reads a server's answer to before it raises RecursionError, as
// LiteLLM's /v1/models listing measures in the pinned image: the C recursion limit less how deep
// its stack is when it reads the body, which is two levels deeper for a deployment's model than for
// the listed name.
const (
	listedJSONDepth     = 9979
	deploymentJSONDepth = 9977
)

// lookupOutcome is how _look_up_model_info ended.
type lookupOutcome int

const (
	// lookupMissing raised (ModelNotMappedError): nothing is cached
	lookupMissing lookupOutcome = iota
	// lookupFound answered: lru_cache keeps it
	lookupFound
	// lookupFailed answered with a failed server lookup's default (FailedLookup): it is kept for
	// failedLookupRetry
	lookupFailed
)

// lookupCache is VersionCached of _cached_get_model_info: the answers of the lookups that
// answered, by an lru_cache of CacheSize, and the failed server lookups' defaults, each kept for
// failedLookupRetry, the CacheSize latest. A Catalog's rows do not change once it is made, so its
// cache is the model cost map version's.
type lookupCache struct {
	// flight is held through a lookup of a model, whose answer the next one of that model finds.
	// LiteLLM sends a server lookup synchronously on its event loop, where every other waits for it;
	// here those of other models do not, so that a server that does not answer holds up its own only
	flight keylock.Map
	mu     sync.Mutex
	size   int
	now    func() time.Time
	// lru are the answers, most recently used first
	lru     *list.List
	answers map[string]*list.Element
	// failures are the failed lookups, latest last
	failures     *list.List
	failureIndex map[string]*list.Element
}

type cachedAnswer struct {
	model string
	info  ModelInfo
}

type failedAnswer struct {
	model string
	info  ModelInfo
	at    time.Time
}

func newLookupCache(size int) *lookupCache {
	return &lookupCache{size: size, now: time.Now, lru: list.New(), answers: map[string]*list.Element{},
		failures: list.New(), failureIndex: map[string]*list.Element{}}
}

// get is the answer kept for model: a failure of less than failedLookupRetry ago, else an answer
// (which becomes the most recently used).
func (c *lookupCache) get(model string) (ModelInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.failureIndex[model]; ok {
		if f := e.Value.(*failedAnswer); c.now().Sub(f.at) < failedLookupRetry {
			return f.info, true
		}
	}
	if e, ok := c.answers[model]; ok {
		c.lru.MoveToFront(e)
		return e.Value.(*cachedAnswer).info, true
	}
	return ModelInfo{}, false
}

// put keeps what a lookup of model ended with.
func (c *lookupCache) put(model string, info ModelInfo, outcome lookupOutcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch outcome {
	case lookupFound:
		// lru_cache(maxsize): none kept for a size of 0 or less
		if _, ok := c.answers[model]; ok || c.size <= 0 {
			return
		}
		c.answers[model] = c.lru.PushFront(&cachedAnswer{model: model, info: info})
		if c.lru.Len() > c.size {
			oldest := c.lru.Back()
			c.lru.Remove(oldest)
			delete(c.answers, oldest.Value.(*cachedAnswer).model)
		}
	case lookupFailed:
		if e, ok := c.failureIndex[model]; ok {
			c.failures.Remove(e)
		}
		c.failureIndex[model] = c.failures.PushBack(&failedAnswer{model: model, info: info, at: c.now()})
		if c.failures.Len() > c.size {
			oldest := c.failures.Front()
			c.failures.Remove(oldest)
			delete(c.failureIndex, oldest.Value.(*failedAnswer).model)
		}
	}
}

// WithServers is c asking the providers' servers through client, as settings say, with a cache of
// its own. Without servers (DefaultCatalog's), every server is one that cannot be reached.
func (c *Catalog) WithServers(client ServerClient, settings ServerSettings) *Catalog {
	out := *c
	out.client, out.settings = client, settings
	out.cache = newLookupCache(settings.CacheSize)
	return &out
}

// cachedLookup is _cached_get_model_info(model): the answer kept for model, else a lookup, whose
// answer is kept (lookupCache). maxDepth is how deeply a server's answer may nest at the caller.
func (c *Catalog) cachedLookup(model string, maxDepth int) (ModelInfo, bool) {
	info, ok, _ := c.cachedLookupFor(context.Background(), model, maxDepth)
	return info, ok
}

// cachedLookupFor is cachedLookup for a caller that waits no longer than ctx for another's lookup of
// model: it gives up with ctx's error. A lookup it sends itself goes on to its end (see send).
func (c *Catalog) cachedLookupFor(ctx context.Context, model string, maxDepth int) (ModelInfo, bool, error) {
	unlock, err := c.cache.flight.Lock(ctx, model)
	if err != nil {
		return ModelInfo{}, false, err
	}
	defer unlock()
	if info, ok := c.cache.get(model); ok {
		return info, true, nil
	}
	info, outcome := c.lookup(model, false, maxDepth)
	c.cache.put(model, info, outcome)
	return info, outcome != lookupMissing, nil
}

// errNoServer is the failure of a catalog that reaches no server.
var errNoServer = errors.New("no server can be reached")

func (c *Catalog) send(req ServerRequest) (ServerResponse, error) {
	if c.client == nil {
		return ServerResponse{}, errNoServer
	}
	// LiteLLM's lookup is a synchronous call a client going away does not cancel
	return c.client.Send(context.Background(), req)
}

// errServerAnswer is an answer of a server get_model_info cannot read (an exception it logs and
// falls back to the cost map for).
var errServerAnswer = errors.New("could not read the model info")

// serverLookup is the provider config's look_up_model_info for model (of provider): handled false
// where it answers None or raises, which _look_up_model_info goes on from with the cost map.
func (c *Catalog) serverLookup(model, provider string, maxDepth int) (ModelInfo, lookupOutcome, bool) {
	var info ModelInfo
	var outcome lookupOutcome
	var err error
	switch provider {
	case "ollama", "ollama_chat":
		if c.staticOllama(model) {
			return ModelInfo{}, lookupMissing, false
		}
		info, outcome, err = c.ollamaLookup(model, maxDepth)
	case "lemonade":
		info, outcome, err = c.lemonadeLookup(model, maxDepth)
	default:
		return ModelInfo{}, lookupMissing, false
	}
	if err != nil {
		slog.Warn(fmt.Sprintf("Could not get dynamic model info for model=%s, provider=%s; falling back to the static cost map: %v", model, provider, err))
		return ModelInfo{}, lookupMissing, false
	}
	return info, outcome, true
}

// stripOllamaPrefix is OllamaModelInfo._strip_ollama_model_prefix.
func stripOllamaPrefix(model string) string {
	if strings.HasPrefix(model, "ollama/") || strings.HasPrefix(model, "ollama_chat/") {
		_, rest, _ := strings.Cut(model, "/")
		return rest
	}
	return model
}

// staticOllama is OllamaModelInfo._is_static_ollama_model: whether the cost map (with what the
// router registered) has the model under any of its names, in any case.
func (c *Catalog) staticOllama(model string) bool {
	stripped := stripOllamaPrefix(model)
	for _, name := range []string{model, stripped, "ollama/" + stripped, "ollama_chat/" + stripped} {
		if _, ok := c.lower[strings.ToLower(name)]; ok {
			return true
		}
	}
	return false
}

// ollamaServerSuffixes are the API paths OllamaModelInfo.get_server_api_base cuts off a base.
var ollamaServerSuffixes = []string{"/api/generate", "/api/chat", "/api/embed", "/api/embeddings", "/api/show", "/api/tags", "/v1/systemone"}

// ollamaLookup is OllamaModelInfo._look_up_runtime_model_info: POST /api/show {"name": model} to
// the server, the model's context window the first of its model_info's entries named with
// context_length. A server that cannot be reached or answers an error status answers chat with no
// window (FailedLookup); an answer that is not a JSON object whose model_info is one is an error.
func (c *Catalog) ollamaLookup(model string, maxDepth int) (ModelInfo, lookupOutcome, error) {
	name := stripOllamaPrefix(model)
	failed := ModelInfo{Key: name, Mode: "chat", Provider: "ollama"}
	base := strings.TrimRight(cmp.Or(c.settings.OllamaAPIBase, "http://localhost:11434"), "/")
	for _, suffix := range ollamaServerSuffixes {
		if cut, ok := strings.CutSuffix(base, suffix); ok {
			base = cut
			break
		}
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if key := c.settings.OllamaAPIKey; key != "" {
		header.Set("Authorization", "Bearer "+key)
	}
	url, err := joinAPIBase(base, "api/show")
	var resp ServerResponse
	if err == nil {
		resp, err = c.send(ServerRequest{Method: http.MethodPost, URL: url, Header: header, Body: []byte(`{"name":` + pyJSONString(name) + `}`)})
	}
	if err != nil || resp.StatusCode/100 != 2 {
		slog.Debug("OllamaError: Could not get model info.")
		return failed, lookupFailed, nil
	}
	v, err := pyLoads(resp.Body, maxDepth)
	if err != nil {
		return ModelInfo{}, lookupMissing, err
	}
	top, ok := v.(*pyDict)
	if !ok {
		return ModelInfo{}, lookupMissing, fmt.Errorf("%w: the answer is not an object", errServerAnswer)
	}
	var fields any = &pyDict{}
	if f, ok := top.get("model_info"); ok {
		fields = f
	}
	d, ok := fields.(*pyDict)
	if !ok {
		return ModelInfo{}, lookupMissing, fmt.Errorf("%w: model_info is not an object", errServerAnswer)
	}
	var window any
	for _, k := range d.keys {
		if strings.Contains(k, "context_length") {
			window = d.vals[k]
			break
		}
	}
	return ModelInfo{Key: name, Mode: "chat", MaxInputTokens: window, MaxOutputTokens: window, Provider: "ollama"}, lookupFound, nil
}

// lemonadeDefaultKey is LemonadeChatConfig._DEFAULT_API_KEY, which is sent as no key.
const lemonadeDefaultKey = "lemonade"

// lemonadeLookup is LemonadeChatConfig.look_up_model_info: GET /models/{model} of the server's
// API, the model's context window the first positive int of its recipe_options' ctx_size,
// max_input_tokens, context_window and max_context_window, its output limit max_output_tokens. A
// server that cannot be reached, answers an error status or a body that is not JSON answers chat
// with no window (FailedLookup); JSON that is not an object is an error.
func (c *Catalog) lemonadeLookup(model string, maxDepth int) (ModelInfo, lookupOutcome, error) {
	if rest, ok := strings.CutPrefix(model, "lemonade/"); ok {
		model = rest
	}
	failed := ModelInfo{Key: "lemonade/" + model, Mode: "chat", Provider: "lemonade"}
	base := cmp.Or(c.settings.LemonadeAPIBase, "http://localhost:8000/api/v1")
	server := strings.TrimSuffix(strings.TrimRight(base, "/"), "/chat/completions")
	header := http.Header{}
	if key := cmp.Or(c.settings.LemonadeAPIKey, lemonadeDefaultKey); key != lemonadeDefaultKey {
		header.Set("Authorization", "Bearer "+key)
	}
	url, err := joinAPIBase(server, "models/"+pyQuote(model))
	var resp ServerResponse
	if err == nil {
		resp, err = c.send(ServerRequest{Method: http.MethodGet, URL: url, Header: header})
	}
	var v any
	if err == nil && resp.StatusCode/100 == 2 {
		v, err = pyLoads(resp.Body, maxDepth)
	}
	if err != nil || resp.StatusCode/100 != 2 {
		slog.Debug("LemonadeError: Could not get model info.")
		return failed, lookupFailed, nil
	}
	fields, ok := v.(*pyDict)
	if !ok {
		return ModelInfo{}, lookupMissing, fmt.Errorf("%w: the answer is not an object", errServerAnswer)
	}
	output, _ := fields.get("max_output_tokens")
	info := failed
	info.MaxInputTokens = bigOrNil(lemonadeContextWindow(fields))
	info.MaxOutputTokens = bigOrNil(positiveInt(output))
	return info, lookupFound, nil
}

// lemonadeContextWindow is LemonadeChatConfig._get_context_window.
func lemonadeContextWindow(fields *pyDict) *big.Int {
	// _get_provider_specific_entry: provider_specific_entry (an object), with the fields of the
	// answer itself laid over it
	entry := &pyDict{}
	if v, ok := fields.get("provider_specific_entry"); ok {
		if d, ok := v.(*pyDict); ok {
			for _, k := range d.keys {
				entry.set(k, d.vals[k])
			}
		}
	}
	for _, k := range []string{"recipe_options", "context_window", "max_context_window"} {
		if v, ok := fields.get(k); ok {
			entry.set(k, v)
		}
	}
	var ctxSize any
	if v, ok := entry.get("recipe_options"); ok {
		if d, ok := v.(*pyDict); ok {
			ctxSize, _ = d.get("ctx_size")
		}
	}
	maxInput, _ := fields.get("max_input_tokens")
	window, _ := entry.get("context_window")
	maxWindow, _ := entry.get("max_context_window")
	for _, v := range []any{ctxSize, maxInput, window, maxWindow} {
		if n := positiveInt(v); n != nil {
			return n
		}
	}
	return nil
}

// positiveInt is LemonadeChatConfig._get_positive_int: an int (not a bool or a float), or a str
// int() reads, that is positive; nil for anything else.
func positiveInt(v any) *big.Int {
	var n *big.Int
	switch x := v.(type) {
	case *big.Int:
		n = x
	case string:
		var ok bool
		if n, ok = pyParseInt(x); !ok {
			return nil
		}
	default:
		return nil
	}
	if n.Sign() <= 0 {
		return nil
	}
	return n
}

// bigOrNil is n as a ModelInfo field: nil (None) for none.
func bigOrNil(n *big.Int) any {
	if n == nil {
		return nil
	}
	return n
}

// pyQuote is urllib.parse.quote(s, safe=""): every byte of s's UTF-8 but ASCII letters, digits and
// _.-~ percent-encoded.
func pyQuote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_.-~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// joinAPIBase is join_api_base (litellm_core_utils/url_utils.py): the base without its trailing
// slashes (keeping a bare scheme, and those before a query), then route. An error is what
// urlsplit raises for the base.
func joinAPIBase(base, route string) (string, error) {
	stripped := strings.TrimRight(base, "/")
	parts, err := pyURLSplit(stripped)
	if err != nil {
		return "", err
	}
	trimmed := stripped
	switch {
	case parts.scheme != "" && parts.netloc == "" && parts.path == "" && parts.query == "" && parts.fragment == "":
		trimmed = base
	case parts.query != "" && strings.HasSuffix(parts.path, "/"):
		before, query, _ := strings.Cut(stripped, "?")
		trimmed = strings.TrimRight(before, "/") + "?" + query
	}
	return trimmed + "/" + strings.TrimLeft(route, "/"), nil
}

type urlParts struct{ scheme, netloc, path, query, fragment string }

var (
	errInvalidIPv6 = errors.New("invalid IPv6 URL")
	ipvFuture      = regexp.MustCompile(`\Av[a-fA-F0-9]+\..+\z`)
)

// pyURLSplit is urllib.parse.urlsplit as far as join_api_base reads it: the parts of url, an error
// where it raises ValueError for a netloc's brackets. The NFKC check of a netloc past ASCII is not
// made.
func pyURLSplit(url string) (urlParts, error) {
	url = strings.TrimLeftFunc(url, func(r rune) bool { return r <= ' ' })
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	var p urlParts
	if i := strings.IndexByte(url, ':'); i > 0 && isASCIIAlpha(url[0]) && strings.IndexFunc(url[:i], func(r rune) bool {
		schemeChar := r < 128 && isASCIIAlpha(byte(r)) || '0' <= r && r <= '9' || r == '+' || r == '-' || r == '.'
		return !schemeChar
	}) < 0 {
		p.scheme, url = strings.ToLower(url[:i]), url[i+1:]
	}
	if strings.HasPrefix(url, "//") {
		end := len(url)
		if i := strings.IndexAny(url[2:], "/?#"); i >= 0 {
			end = 2 + i
		}
		p.netloc, url = url[2:end], url[end:]
		open, closed := strings.Contains(p.netloc, "["), strings.Contains(p.netloc, "]")
		if open != closed {
			return urlParts{}, errInvalidIPv6
		}
		if open {
			if err := checkBracketedNetloc(p.netloc); err != nil {
				return urlParts{}, err
			}
		}
	}
	if i := strings.IndexByte(url, '#'); i >= 0 {
		url, p.fragment = url[:i], url[i+1:]
	}
	if i := strings.IndexByte(url, '?'); i >= 0 {
		url, p.query = url[:i], url[i+1:]
	}
	p.path = url
	return p, nil
}

func isASCIIAlpha(c byte) bool { return 'a' <= c|0x20 && c|0x20 <= 'z' }

// checkBracketedNetloc is _check_bracketed_netloc: the host in brackets is an IPv6 address or an
// IPvFuture, with nothing before the bracket and only a port after it.
func checkBracketedNetloc(netloc string) error {
	hostPort := netloc[strings.LastIndex(netloc, "@")+1:]
	before, bracketed, ok := strings.Cut(hostPort, "[")
	var host string
	if ok {
		if before != "" {
			return errInvalidIPv6
		}
		var port string
		host, port, _ = strings.Cut(bracketed, "]")
		if port != "" && !strings.HasPrefix(port, ":") {
			return errInvalidIPv6
		}
	} else {
		// the brackets are in the user info: the host is checked as one in brackets all the same
		host, _, _ = strings.Cut(hostPort, ":")
	}
	if strings.HasPrefix(host, "v") {
		if !ipvFuture.MatchString(host) {
			return errInvalidIPv6
		}
		return nil
	}
	if a, err := netip.ParseAddr(host); err != nil || !a.Is6() {
		return errInvalidIPv6
	}
	return nil
}
