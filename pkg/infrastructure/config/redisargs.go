package config

import (
	"cmp"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
)

// redisArgs are the arguments LiteLLM hands redis-py for a connection (_redis.py), by their names:
// the settings over the REDIS_* variables.
type redisArgs struct {
	values map[string]any
	// label names an argument in an error or a warning.
	label func(arg string) string
	// poolTimeout is how long LiteLLM waits for a free connection (REDIS_CONNECTION_POOL_TIMEOUT); 0 is
	// its default.
	poolTimeout time.Duration
}

// redisEnvArgs are the arguments of the client of redis-py (5.3.1, LiteLLM's), each of which LiteLLM
// reads from the variable REDIS_ and its name (_get_redis_env_kwarg_mapping).
var redisEnvArgs = []string{
	"aws_iam_auth", "aws_iam_cache_name", "aws_iam_region", "aws_iam_serverless", "aws_iam_user_name",
	"azure_client_id", "azure_client_secret", "azure_redis_ad_token", "azure_tenant_id",
	"cache", "cache_config", "charset", "client_name", "db", "decode_responses", "encoding",
	"encoding_errors", "errors", "event_dispatcher", "gcp_service_account", "gcp_ssl_ca_certs",
	"health_check_interval", "host", "lib_name", "lib_version", "max_connections", "password", "port",
	"protocol", "redis_connect_func", "retry_on_error", "retry_on_timeout", "single_connection_client",
	"socket_connect_timeout", "socket_keepalive", "socket_keepalive_options", "socket_timeout", "ssl",
	"ssl_ca_certs", "ssl_ca_data", "ssl_ca_path", "ssl_cert_reqs", "ssl_certfile", "ssl_check_hostname",
	"ssl_ciphers", "ssl_keyfile", "ssl_min_version", "ssl_ocsp_context", "ssl_ocsp_expected_cert",
	"ssl_password", "ssl_validate_ocsp", "ssl_validate_ocsp_stapled", "unix_socket_path", "url", "username",
}

// redisURLArgs are the arguments LiteLLM still uses next to a URL (_get_redis_url_kwargs); it
// ignores any other, known to redis-py or not, but for redisOwnArgs.
var redisURLArgs = []string{
	"client_name", "connection_pool", "credential_provider", "decode_responses", "encoder_class", "encoding",
	"encoding_errors", "event_dispatcher", "health_check_interval", "lib_name", "lib_version",
	"max_connections", "parser_class", "protocol", "redis_connect_func", "retry_on_error",
	"retry_on_timeout", "socket_connect_timeout", "socket_keepalive", "socket_keepalive_options",
	"socket_read_size", "socket_timeout", "socket_type", "url", "username",
}

// redisOwnArgs are the arguments that count next to a URL too, though they are not the connection's: LiteLLM's
// RedisCache takes the namespace, and connects to a cluster in place of the URL. It uses no Sentinel there,
// which is worth a warning.
var redisOwnArgs = []string{"namespace", "startup_nodes", "sentinel_nodes"}

// redisTLSArgs are the arguments of redis-py's connection over TLS.
var redisTLSArgs = []string{
	"ssl_ca_certs", "ssl_ca_data", "ssl_cert_reqs", "ssl_certfile", "ssl_check_hostname", "ssl_ciphers",
	"ssl_keyfile", "ssl_min_version",
}

// newRedisArgs layers the settings over the variables. RedisCache takes host, port, password and
// socket_timeout itself and drops a null one, so the variable shows; any other null hides it. A host, a
// cluster or a Sentinel in the settings hides REDIS_URL, and socket_timeout is 5 s unless the settings give
// it null.
func newRedisArgs(settings map[string]any, env func(string) (string, bool), label func(string) string) redisArgs {
	a := redisArgs{values: map[string]any{}, label: label}
	for _, k := range redisEnvArgs {
		if v, ok := env("REDIS_" + strings.ToUpper(k)); ok {
			a.values[k] = v
		}
	}
	if v, ok := env("REDIS_CONNECTION_POOL_TIMEOUT"); ok {
		if n, ok := pyInt(v); ok {
			a.poolTimeout = max(seconds(float64(n)), 1)
		}
	}
	if settings["url"] == nil && (settings["host"] != nil || settings["startup_nodes"] != nil || settings["sentinel_nodes"] != nil) {
		delete(a.values, "url")
	}
	if _, ok := settings["socket_timeout"]; !ok {
		delete(a.values, "socket_timeout")
	}
	for k, v := range settings {
		if v == nil && slices.Contains([]string{"host", "port", "password", "socket_timeout"}, k) {
			continue
		}
		a.values[k] = v
	}
	return a
}

// options are the connection the arguments describe, as LiteLLM reads them (get_redis_client and
// get_redis_connection_pool) and redis-py uses them, with a warning for each one meteor-llm has no
// equivalent of. The error is a setting LiteLLM does not start with. A setting it starts with but
// that makes redis-py fail every call is Options.Fail.
func (a redisArgs) options() (redisstore.Options, []string, error) {
	p := &redisArgReader{redisArgs: a}
	p.o.PoolTimeout = a.poolTimeout
	p.auth()
	if url, ok := a.values["url"]; ok && url != nil {
		text, ok := url.(string)
		if !ok {
			p.refuse("url", "is not a string")
		} else if !slices.ContainsFunc([]string{"redis://", "rediss://", "unix://"}, func(scheme string) bool { return strings.HasPrefix(text, scheme) }) {
			// an empty one too, as a variable set to nothing gives: the host next to it does not count
			p.refuse("url", "does not start with redis://, rediss:// or unix://")
		}
		p.o.URL = text
		for k := range a.values {
			if !slices.Contains(redisURLArgs, k) && !slices.Contains(redisOwnArgs, k) {
				delete(a.values, k)
			}
		}
		p.query()
	} else {
		p.address()
		p.db()
		p.o.TLS = redisBool(a.values["ssl"])
		if !p.o.TLS {
			// LiteLLM drops them (_tls_only_settings)
			for _, k := range redisTLSArgs {
				delete(a.values, k)
			}
		}
	}
	p.tls()
	for _, k := range slices.Sorted(maps.Keys(a.values)) {
		p.argument(k, a.values[k])
	}
	if p.noRetry {
		p.o.Retry = false
	}
	return p.o, p.warnings, errors.Join(p.errs...)
}

// redisArgReader reads the arguments into o.
type redisArgReader struct {
	redisArgs
	o        redisstore.Options
	warnings []string
	errs     []error
	noRetry  bool
}

// refuse is an argument LiteLLM does not start with. No message quotes a value: it may be a secret.
func (p *redisArgReader) refuse(arg, why string) {
	p.errs = append(p.errs, fmt.Errorf("%s %s", p.label(arg), why))
}

// fail is an argument redis-py fails every call with.
func (p *redisArgReader) fail(arg, why string) {
	if p.o.Fail == nil {
		p.o.Fail = fmt.Errorf("%s %s", p.label(arg), why)
		p.warnings = append(p.warnings, p.o.Fail.Error()+": every call to this Redis fails, as LiteLLM's do")
	}
}

func (p *redisArgReader) unsupported(arg string) {
	p.warnings = append(p.warnings, p.label(arg)+" is not supported: left out")
}

// objectArg is an argument that takes an object of Python's, which a config cannot hold.
const objectArg = "is not a value a config can give"

// auth drops LiteLLM's settings of cloud identities, which meteor-llm does not log in with.
func (p *redisArgReader) auth() {
	v := p.values
	if s, ok := v["gcp_service_account"]; ok && s != nil {
		p.unsupported("gcp_service_account")
	}
	if strings.EqualFold(fmt.Sprint(v["azure_redis_ad_token"]), "true") {
		p.unsupported("azure_redis_ad_token")
	}
	if redisBool(v["aws_iam_auth"]) {
		if url, ok := v["url"].(string); ok && !strings.HasPrefix(strings.ToLower(url), "rediss://") || !ok && !redisBool(v["ssl"]) {
			p.refuse("aws_iam_auth", "needs TLS")
		}
		p.unsupported("aws_iam_auth")
	}
	for _, k := range redisEnvArgs {
		if strings.HasPrefix(k, "aws_") || strings.HasPrefix(k, "gcp_") || strings.HasPrefix(k, "azure_") {
			delete(v, k)
		}
	}
}

// address is host and port: a port that is text but no number is redis-py's own.
func (p *redisArgReader) address() {
	host, ok := p.values["host"]
	switch h := host.(type) {
	case string:
		if h == "" {
			// (Go would connect to this host)
			p.fail("host", "is empty")
			return
		}
		port := defaultRedisPort
		switch v := p.values["port"].(type) {
		case nil:
		case int:
			port = strconv.Itoa(v)
		case string:
			if n, ok := pyInt(v); ok {
				port = strconv.Itoa(n)
			}
		default:
			p.fail("port", "is not a whole number")
		}
		p.o.Addr = net.JoinHostPort(h, port)
	default:
		if pyTruth(p.values["startup_nodes"]) || p.values["sentinel_nodes"] != nil {
			return // refused as what they are
		}
		if !ok || h == nil {
			p.errs = append(p.errs, errors.New("a Redis with no host and no url"))
			return
		}
		p.fail("host", "is not a string")
	}
}

// db is what SELECT is sent, when it is anything: redis-py sends no SELECT for a false value.
func (p *redisArgReader) db() {
	v := p.values["db"]
	if s, ok := v.(string); ok {
		v, _ = pyInt(s) // text that is no number is dropped
	}
	if n, ok := v.(int); ok && n >= 0 {
		p.o.DB = n
	} else if pyTruth(v) {
		p.fail("db", "is not a database number")
	}
}

// argument reads one of the arguments a URL and a host share, or one that has no place here.
func (p *redisArgReader) argument(k string, v any) {
	o := &p.o
	if o.URL == "" && slices.Contains([]string{"encoder_class", "parser_class", "socket_read_size", "socket_type"}, k) {
		p.refuse(k, "is not an argument of a Redis connection without a URL")
		return
	}
	switch k {
	case "host", "port", "db", "url", "ssl", "socket_type":
	case "ssl_ca_certs", "ssl_ca_data", "ssl_cert_reqs", "ssl_certfile", "ssl_check_hostname", "ssl_ciphers",
		"ssl_keyfile", "ssl_min_version": // tls read them
	case "username":
		o.Username = p.text(k, v)
	case "password":
		o.Password = p.text(k, v)
	case "namespace":
		if s, ok := v.(string); ok {
			o.Namespace = s
		} else if v != nil {
			p.refuse(k, "is not a string")
		}
	case "client_name":
		o.ClientName = p.text(k, v)
	case "lib_name":
		name := p.text(k, v)
		o.LibName = &name
	case "lib_version":
		version := p.text(k, v)
		o.LibVersion = &version
	case "protocol":
		p.protocol(v)
	case "max_connections":
		p.maxConnections(v)
	case "health_check_interval":
		p.healthCheck(v)
	case "retry_on_timeout":
		o.Retry = redisBool(v)
	case "retry_on_error":
		p.retryOnError(v)
	case "socket_timeout":
		o.Timeout = p.seconds(k, v)
	case "socket_connect_timeout":
		if v != nil {
			o.ConnectTimeout = p.seconds(k, v)
		}
	case "socket_keepalive":
		o.KeepAlive = redisBool(v)
	case "socket_keepalive_options":
		p.keepAliveOptions(v)
	case "socket_read_size":
		if n, ok := v.(int); (!ok || n <= 0) && v != true {
			p.fail(k, "is not a size")
		}
	case "encoding":
		switch s, ok := v.(string); {
		case !ok:
			p.fail(k, "is not a string")
		case !slices.Contains([]string{"utf-8", "utf8", "u8"}, strings.NewReplacer("_", "-").Replace(strings.ToLower(s))):
			p.unsupported(k)
		}
	case "encoding_errors":
		if _, ok := v.(string); !ok {
			p.fail(k, "is not a string")
		}
	case "redis_flush_size", "retry", "decode_responses":
		// nothing LiteLLM does with the connection changes with them
	case "event_dispatcher":
		// redis-py's client uses it when it is made, and next to a URL only when it connects
		switch {
		case v == nil:
		case o.URL != "":
			p.fail(k, objectArg)
		default:
			p.refuse(k, objectArg)
		}
	case "credential_provider", "redis_connect_func":
		if v != nil {
			p.fail(k, objectArg)
		}
	case "encoder_class", "parser_class":
		p.fail(k, objectArg)
	case "cache", "cache_config", "charset", "connection_pool", "errors", "single_connection_client", "ssl_ca_path",
		"ssl_ocsp_context", "ssl_ocsp_expected_cert", "ssl_password", "ssl_validate_ocsp", "ssl_validate_ocsp_stapled",
		"unix_socket_path":
		// redis.Redis takes them, and redis.asyncio's does not
		p.fail(k, "is not an argument of an asynchronous connection")
	case "startup_nodes":
		if pyTruth(v) {
			p.refuse(k, "is a Redis cluster, which is not supported")
		}
	case "sentinel_nodes", "service_name", "sentinel_password":
		if o.URL != "" {
			if text, ok := v.(string); ok && !json.Valid([]byte(text)) {
				p.refuse(k, "is not JSON")
			} else if v != nil {
				p.unsupported(k)
			}
			return
		}
		p.refuse(k, "is a Redis Sentinel, which is not supported")
	default:
		p.refuse(k, "is not an argument of a Redis connection")
	}
}

// retryOnError is a list redis-py adds the timeouts of retry_on_timeout to. What YAML can hold names
// no exception: redis-py breaks on it at the first error, unretried.
func (p *redisArgReader) retryOnError(v any) {
	list, isList := v.([]any)
	if !redisBool(p.values["retry_on_timeout"]) {
		if _, number := pyNumber(v); number && pyTruth(v) {
			p.fail("retry_on_error", "is not a list")
		}
		return
	}
	switch {
	case isList:
		p.noRetry = len(list) != 0
	case pyTruth(v) && p.o.URL == "":
		p.refuse("retry_on_error", "is not a list")
	default:
		p.fail("retry_on_error", "is not a list")
	}
}

// query are the options of the URL, which win over the arguments (redis-py's parse_url), and the
// database its path names: the digits of it, or none.
func (p *redisArgReader) query() {
	u, err := url.Parse(p.o.URL)
	if err != nil || u.Scheme != "redis" && u.Scheme != "rediss" {
		return // redisstore says what is wrong with it
	}
	path := ""
	if n, ok := pyInt(strings.ReplaceAll(u.Path, "/", "")); ok {
		path = "/" + strconv.Itoa(n)
	}
	host, port := u.Hostname(), u.Port()
	if n, _ := strconv.Atoi(port); n == 0 {
		port = "" // redis-py leaves a port of 0 out
	}
	options, _ := url.ParseQuery(u.RawQuery)
	for _, k := range slices.Sorted(maps.Keys(options)) {
		i := slices.IndexFunc(options[k], func(v string) bool { return v != "" })
		if i < 0 {
			continue // parse_qs drops it
		}
		text := options[k][i]
		if again, err := url.PathUnescape(text); err == nil {
			text = again
		}
		var v any = text
		ok := true
		switch k {
		case "db", "max_connections", "health_check_interval":
			v, ok = pyInt(text)
		case "socket_timeout", "socket_connect_timeout", "timeout":
			v, ok = pyParseFloat(text)
		case "socket_keepalive", "retry_on_timeout", "ssl_check_hostname":
			v = !slices.Contains([]string{"0", "F", "FALSE", "N", "NO"}, strings.ToUpper(text))
		case "protocol":
			if n, isInt := pyInt(text); isInt {
				v = n
			} else {
				p.fail("url", "has a protocol that is no number")
			}
		}
		switch {
		case !ok:
			p.refuse("url", "has a "+k+" that is no number")
		case k == "db":
			path = "/" + text
		case k == "timeout":
			p.o.PoolTimeout = max(seconds(v.(float64)), 1)
		case k == "host":
			host = cmp.Or(host, text)
		case k == "port":
			if n, ok := pyInt(text); port != "" {
				continue
			} else if ok && n >= 0 {
				port = strconv.Itoa(n)
			} else {
				p.fail("url", "has a port that is no number")
			}
		case k == "username" || k == "password":
			name, password := "", ""
			if u.User != nil {
				name = u.User.Username()
				password, _ = u.User.Password()
			}
			if k == "username" {
				name = cmp.Or(name, text)
			} else {
				password = cmp.Or(password, text)
			}
			u.User = url.UserPassword(name, password)
		case slices.Contains(redisURLArgs, k) && k != "url" && k != "connection_pool" || u.Scheme == "rediss" && slices.Contains(redisTLSArgs, k):
			p.values[k] = v
		default:
			p.fail("url", "has the option "+strconv.Quote(k)+", which is not an argument of a connection")
		}
	}
	if host != u.Hostname() || port != u.Port() {
		u.Host = net.JoinHostPort(host, cmp.Or(port, defaultRedisPort))
		p.o.URL = u.String()
	}
	if path != u.Path || u.RawQuery != "" {
		u.Path, u.RawPath, u.RawQuery = path, "", ""
		p.o.URL = u.String()
	}
}

// text is an argument sent to Redis: redis-py writes a number as text, and refuses anything else.
func (p *redisArgReader) text(k string, v any) string {
	switch v := v.(type) {
	case string:
		return v
	case int:
		if v != 0 {
			return strconv.Itoa(v)
		}
	case float64:
		if v != 0 {
			return pyFloat(v)
		}
	default:
		if pyTruth(v) {
			p.fail(k, "is not a string")
		}
	}
	return ""
}

// protocol is what HELLO is sent, but for 2; text that is no number leaves redis-py's own.
func (p *redisArgReader) protocol(v any) {
	if s, ok := v.(string); ok {
		n, ok := pyInt(s)
		if !ok {
			return
		}
		v = n
	}
	switch v {
	case 2, 2.0:
		p.o.Protocol = 2
	case 3:
		p.o.Protocol = 3
	default:
		p.fail("protocol", "is not 2 or 3")
	}
}

// maxConnections is the size of the pool: 50 unless given, and no limit for a false value.
func (p *redisArgReader) maxConnections(v any) {
	if s, ok := v.(string); ok {
		n, ok := pyInt(s)
		if !ok {
			return
		}
		v = n
	}
	if v == nil && p.o.URL != "" {
		return
	}
	n, ok := v.(int)
	switch {
	case v == true:
		p.o.MaxConnections = 1
	case !pyTruth(v):
		p.o.MaxConnections = -1
	case !ok || n < 0:
		p.refuse("max_connections", "is not a positive whole number")
	default:
		p.o.MaxConnections = n
	}
}

func (p *redisArgReader) healthCheck(v any) {
	if s, ok := v.(string); ok {
		n, ok := pyInt(s)
		if !ok {
			return
		}
		v = n
	}
	if !pyTruth(v) {
		return
	}
	n, ok := pyNumber(v)
	if !ok || n < 0 {
		p.fail("health_check_interval", "is not a number of seconds")
		return
	}
	p.o.HealthCheck = seconds(n)
}

// seconds is a timeout: text that is no number leaves redis-py's own (0), and one that is not
// positive is over before the call is.
func (p *redisArgReader) seconds(k string, v any) time.Duration {
	if s, ok := v.(string); ok {
		n, ok := pyParseFloat(s)
		if !ok {
			return 0
		}
		v = n
	}
	n, ok := pyNumber(v)
	if !ok || n <= 0 {
		p.fail(k, "is not a positive number of seconds")
		return 0
	}
	return seconds(n)
}

// keepAliveOptions are options of the socket by their number, which a YAML key read as text is not,
// and which LiteLLM does not start with when it is one. redis-py reads them only with socket_keepalive.
func (p *redisArgReader) keepAliveOptions(v any) {
	if options, ok := v.(map[any]any); ok && len(options) != 0 {
		p.refuse("socket_keepalive_options", "has a key that is not a string")
		return
	}
	if pyTruth(v) && redisBool(p.values["socket_keepalive"]) {
		p.fail("socket_keepalive_options", "does not name an option of the socket")
	}
}

// tls are the arguments of a connection over TLS.
func (p *redisArgReader) tls() {
	t := redisstore.TLSOptions{}
	path := func(k string) string {
		s, ok := p.values[k].(string)
		if !ok && pyTruth(p.values[k]) {
			p.fail(k, "is not a string")
		}
		return s
	}
	t.CAFile, t.CAData = path("ssl_ca_certs"), path("ssl_ca_data")
	if pyTruth(p.values["ssl_certfile"]) && pyTruth(p.values["ssl_keyfile"]) {
		t.CertFile, t.KeyFile = path("ssl_certfile"), path("ssl_keyfile")
	}
	if v, ok := p.values["ssl_cert_reqs"]; ok {
		switch v {
		case nil, "none":
			t.NoVerify = true
		case "optional", "required":
		default:
			p.fail("ssl_cert_reqs", "is not none, optional or required")
		}
	}
	// the host's name is checked unless the config says not to: redis-py 5.3.1 does not check it by
	// default, later ones do (see TLSOptions). Python's ssl refuses the check without a verified
	// certificate, but only one the config asks for is an error: none alone turns both off.
	if v := p.values["ssl_check_hostname"]; v != nil && v != "" {
		check := redisBool(v)
		if check && t.NoVerify {
			p.fail("ssl_check_hostname", "is set with ssl_cert_reqs: none")
		}
		t.AnyHost = !check && !t.NoVerify
	}
	switch v := p.values["ssl_min_version"]; v {
	case nil, -2: // TLSVersion.MINIMUM_SUPPORTED
	case -1: // TLSVersion.MAXIMUM_SUPPORTED
		t.MinVersion = tls.VersionTLS13
	default:
		if n, ok := v.(int); ok && n >= 0x300 && n <= tls.VersionTLS13 {
			t.MinVersion = uint16(n)
		} else {
			p.fail("ssl_min_version", "is not a TLS version")
		}
	}
	switch p.values["ssl_ciphers"].(type) {
	case nil:
	case string:
		p.unsupported("ssl_ciphers")
	default:
		p.fail("ssl_ciphers", "is not a string")
	}
	if t != (redisstore.TLSOptions{}) {
		p.o.TLSOptions = &t
	}
}

// pyInt is Python's int() of a text. Python's numbers have no largest one: a longer number is Go's largest.
func pyInt(s string) (int, bool) {
	n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(s), "_", ""))
	return n, err == nil || errors.Is(err, strconv.ErrRange)
}

// pyParseFloat is Python's float() of a text.
func pyParseFloat(s string) (float64, bool) {
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return n, err == nil
}

// pyNumber is a value Python counts with, True being 1.
func pyNumber(v any) (float64, bool) {
	switch v := v.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

// pyFloat is Python's repr of a number short enough to be a name or a password.
func pyFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pyTruth is Python's truth of a value of a config.
func pyTruth(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []any:
		return len(v) != 0
	case map[string]any:
		return len(v) != 0
	case map[any]any:
		return len(v) != 0
	}
	n, ok := pyNumber(v)
	return !ok || n != 0
}
