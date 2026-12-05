package connections

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/httpx"
)

// dbTimeLayout is the UTC, second-precision timestamp format used in the control database.
const dbTimeLayout = "2006-01-02T15:04:05Z"

// secretNameRe mirrors the vault secret name grammar (kept local to avoid importing internal/vault,
// which would create a cycle once the broker resolves secrets through the vault).
var secretNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

var tokenRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// SecretResolver is the in-process plaintext source (implemented by *vault.Vault). Its results must
// never be logged, returned to clients, or handed to app JavaScript (SEC-01, AC-13).
type SecretResolver interface {
	Resolve(ctx context.Context, name string) ([]byte, error)
}

// Request is one brokered call from an app.
type Request struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   map[string]string `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

// Response is the upstream reply, reduced to what an app may see.
type Response struct {
	Status    int               `json:"status"`
	Headers   map[string]string `json:"headers"`
	Body      json.RawMessage   `json:"body,omitempty"`
	BodyText  string            `json:"bodyText,omitempty"`
	Truncated bool              `json:"truncated"`
}

// Broker enforces connection policy and performs the only outbound requests an app may trigger.
type Broker struct {
	Registry *Registry
	Secrets  SecretResolver
	Client   *http.Client // built with SafeTransport: checked dialing, no proxy inheritance
	Log      *slog.Logger
}

// NewBroker returns a broker with an http.Client whose transport is replaced per connection.
func NewBroker(reg *Registry, secrets SecretResolver, log *slog.Logger) *Broker {
	if log == nil {
		log = slog.Default()
	}
	return &Broker{Registry: reg, Secrets: secrets, Log: log, Client: &http.Client{}}
}

// Caller headers the broker forwards upstream. Everything else from the caller is dropped, and the
// stripped list below is dropped explicitly so a caller can never smuggle credentials or Host.
var (
	safeCallerHeaders = map[string]bool{
		"Accept":        true,
		"Content-Type":  true,
		"If-None-Match": true,
		"X-Request-Id":  true,
	}
	strippedCallerHeaders = map[string]bool{
		"Authorization":       true,
		"Accept-Encoding":     true,
		"Cookie":              true,
		"Set-Cookie":          true,
		"Host":                true,
		"Content-Length":      true,
		"Transfer-Encoding":   true,
		"Connection":          true,
		"Keep-Alive":          true,
		"Upgrade":             true,
		"Proxy-Authenticate":  true,
		"Proxy-Authorization": true,
		"Te":                  true,
		"Trailer":             true,
	}
)

// responseHeaderAllow is keyed by http.CanonicalHeaderKey spelling ("ETag" canonicalises to "Etag").
var responseHeaderAllow = map[string]bool{
	"Content-Type":  true,
	"Etag":          true,
	"Cache-Control": true,
}

// validMethod reports a token per RFC 9110 method grammar.
func validMethod(m string) bool {
	if m == "" {
		return false
	}
	for i := 0; i < len(m); i++ {
		if !tokenRe.MatchString(string(m[i])) {
			return false
		}
	}
	return true
}

// validHeaderName reports a RFC 9110 field-name.
func validHeaderName(h string) bool {
	return h != "" && tokenRe.MatchString(h)
}

// Do performs req against the aliased connection on behalf of appID, enforcing the whole policy
// chain (SEC-02, AC-13). Denied requests never reach the network.
func (b *Broker) Do(ctx context.Context, appID, alias string, req Request) (*Response, error) {
	if b.Registry == nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "broker is not configured")
	}
	c, err := b.Registry.Get(ctx, alias)
	if err != nil {
		return nil, err
	}
	if !containsString(c.AppIDs, appID) {
		return nil, httpx.Errorf(httpx.CodeDenied, "connection %q is not granted to this app", alias)
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	if !validMethod(method) {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid method")
	}
	if !containsString(c.Methods, method) {
		return nil, httpx.Errorf(httpx.CodeDenied, "method %s is not allowed for connection %q", method, alias)
	}

	cleanPath, err := checkPath(req.Path, c.PathPrefixes)
	if err != nil {
		return nil, err
	}

	body := []byte(req.Body)
	if int64(len(body)) > c.MaxBytes {
		return nil, httpx.Errorf(httpx.CodeQuota, "request body exceeds %d bytes", c.MaxBytes)
	}

	u := c.Origin + cleanPath
	if len(req.Query) > 0 {
		q := make([]string, 0, len(req.Query))
		for k, v := range req.Query {
			if !tokenRe.MatchString(k) {
				return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid query parameter name")
			}
			q = append(q, urlEncode(k)+"="+urlEncode(v))
		}
		u += "?" + strings.Join(q, "&")
	}

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "cannot build request")
	}
	for name, value := range req.Headers {
		if !validHeaderName(name) {
			return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid header name")
		}
		canonical := http.CanonicalHeaderKey(name)
		switch {
		case strippedCallerHeaders[canonical], strings.EqualFold(canonical, "X-Forwarded-To"):
			continue // silently dropped: caller must not control these
		case strings.HasPrefix(canonical, "X-Forwarded-"):
			continue
		case strings.HasPrefix(canonical, "Proxy-"):
			continue
		case safeCallerHeaders[canonical]:
			hreq.Header.Set(canonical, value)
		}
	}
	hreq.Header.Del("Authorization")
	// RR47-001: the scrub is a byte scan and the transport never decompresses, so the caller must
	// not be able to negotiate an encoded response. Pin identity even though the header is dropped
	// above, so no code path (nor a future allow-list change) can reintroduce Accept-Encoding.
	hreq.Header.Del("Accept-Encoding")
	hreq.Header.Set("Accept-Encoding", "identity")
	hreq.Host = "" // transport derives Host from the registered origin

	var secret []byte
	if c.SecretName != "" {
		if b.Secrets == nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "secret resolution is not configured")
		}
		secret, err = b.Secrets.Resolve(ctx, c.SecretName)
		if err != nil {
			return nil, err
		}
		value := strings.ReplaceAll(c.Inject.Format, "{secret}", string(secret))
		if strings.ContainsAny(value, "\r\n\x00") {
			// A secret carrying control bytes would be a header-injection vector; refuse it loudly.
			return nil, httpx.Errorf(httpx.CodeInternal, "secret %q contains control characters", c.SecretName)
		}
		hreq.Header.Set(c.Inject.Header, value)
	}

	client := b.clientFor(c)

	start := b.now()
	resp, err := client.Do(hreq)
	dur := b.now().Sub(start)
	if err != nil {
		// Log only safe metadata: never the URL query, never a header, never the secret.
		b.Log.Info("connection request failed", "alias", c.Alias, "app", appID, "method", method, "pathLength", len(cleanPath), "ms", dur.Milliseconds())
		var p *httpx.Problem
		if errors.As(err, &p) {
			return nil, p
		}
		var ue *url.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ue) && ue.Timeout()) {
			return nil, httpx.Errorf(httpx.CodeTimeout, "connection %q timed out", alias)
		}
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, httpx.Errorf(httpx.CodeUnavailable, "connection %q could not reach its target", alias)
	}
	defer resp.Body.Close()

	if len(resp.Header.Get("Location")) > 0 && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// Redirects are never followed (SEC-02: no redirect escape), so the secret cannot leak to a
		// second origin. The caller sees the redirect status without the Location header.
		b.Log.Info("connection response", "alias", c.Alias, "app", appID, "method", method, "pathLength", len(cleanPath),
			"status", resp.StatusCode, "ms", dur.Milliseconds(), "redirect", true)
		return &Response{Status: resp.StatusCode, Headers: scrubHeaders(filterHeaders(resp.Header), secret), Truncated: false}, nil
	}

	if refusesEncoding(resp.Header, resp.TransferEncoding) {
		// RR47-001: an encoded body is bytes the scrub cannot see into. Refuse without reading or
		// echoing any of it; the caller gets the same upstream-failure shape as a dead target.
		_ = resp.Body.Close()
		b.Log.Info("connection response refused: content-encoded", "alias", c.Alias, "app", appID, "method", method,
			"pathLength", len(cleanPath), "status", resp.StatusCode, "ms", dur.Milliseconds())
		return nil, httpx.Errorf(httpx.CodeUnavailable, contentEncodedMessage)
	}

	data, truncated, err := readLimited(resp.Body, c.MaxBytes)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "connection %q: could not read response", alias)
	}
	data = scrubBytes(data, secret)
	out := &Response{Status: resp.StatusCode, Headers: scrubHeaders(filterHeaders(resp.Header), secret), Truncated: truncated}
	switch {
	case truncated && len(secret) > 0:
		out.BodyText = "[redacted]"
	case truncated:
		// A partial document cannot be replayed as structured JSON: hand back the raw prefix.
		out.BodyText = textOrBase64(data)
	case isJSON(resp.Header.Get("Content-Type")):
		if !json.Valid(data) {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "connection %q returned malformed JSON", alias)
		}
		out.Body = json.RawMessage(data)
	default:
		out.BodyText = string(scrubBytes([]byte(textOrBase64(data)), secret))
	}
	b.Log.Info("connection response", "alias", c.Alias, "app", appID, "method", method, "pathLength", len(cleanPath),
		"status", resp.StatusCode, "ms", dur.Milliseconds(), "bytes", len(data), "truncated", truncated)
	return out, nil
}

// clientFor derives the per-request http.Client from b.Client: the transport is always rebuilt from
// this connection's dial policy (the policy travels with the connection, so a single shared
// transport would be wrong), no cookie jar is ever inherited, redirects are refused, and the
// connection's timeoutMs bounds the whole exchange.
func (b *Broker) clientFor(c *Connection) *http.Client {
	return &http.Client{
		Transport:     SafeTransport(c),
		Timeout:       time.Duration(c.TimeoutMs) * time.Millisecond,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (b *Broker) now() time.Time { return time.Now() }

// checkPath enforces the path policy: absolute, no traversal before or after decoding, and inside
// one of the registered prefixes after normalisation.
func checkPath(raw string, prefixes []string) (string, error) {
	if raw == "" || !strings.HasPrefix(raw, "/") {
		return "", httpx.Errorf(httpx.CodeDenied, "path must be absolute")
	}
	if strings.Contains(raw, "//") {
		return "", httpx.Errorf(httpx.CodeDenied, "path must not contain empty segments")
	}
	if strings.ContainsAny(raw, "\\") {
		return "", httpx.Errorf(httpx.CodeDenied, "path must not contain backslashes")
	}
	if !utf8.ValidString(raw) {
		return "", httpx.Errorf(httpx.CodeDenied, "path must be valid UTF-8")
	}
	if len(raw) > 4096 {
		return "", httpx.Errorf(httpx.CodeQuota, "path is too long")
	}
	// Reject encoded traversal in the raw form as well as the decoded form below.
	if hasEncodedTraversal(raw) {
		return "", httpx.Errorf(httpx.CodeDenied, "path contains encoded traversal")
	}
	decoded, err := percentDecode(raw)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeDenied, "path contains invalid percent-encoding")
	}
	if !utf8.ValidString(decoded) || strings.ContainsAny(decoded, "\\?#") || strings.Contains(decoded, "..") || strings.IndexFunc(decoded, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", httpx.Errorf(httpx.CodeDenied, "path contains traversal")
	}
	cleaned := path.Clean(decoded)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || !strings.HasPrefix(cleaned, "/") {
		return "", httpx.Errorf(httpx.CodeDenied, "path escapes the connection prefix")
	}
	if !matchesPrefix(cleaned, prefixes) {
		return "", httpx.Errorf(httpx.CodeDenied, "path is outside the allowed prefixes of this connection")
	}
	return cleaned, nil
}

// matchesPrefix reports whether p sits at or below one of the allowed prefixes. Matching is on
// segment boundaries so "/apifoo" cannot satisfy the "/api" prefix.
func matchesPrefix(p string, prefixes []string) bool {
	for _, pre := range prefixes {
		if pre == "/" {
			return true
		}
		if p == pre || strings.HasPrefix(p, strings.TrimSuffix(pre, "/")+"/") {
			return true
		}
	}
	return false
}

// hasEncodedTraversal reports %2e/%2f/%5c tricks and double-encoding in the raw path, before any
// decoding happens (the decoded form is checked again afterwards).
func hasEncodedTraversal(raw string) bool {
	lower := strings.ToLower(raw)
	for _, bad := range []string{"%2e", "%2f", "%5c", "%25", "%00", ".."} {
		if strings.Contains(lower, bad) {
			return true
		}
	}
	return false
}

// percentDecode decodes %XX escapes, rejecting invalid escapes and control bytes.
func percentDecode(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2]) {
			return "", errors.New("invalid percent escape")
		}
		v := hexVal(s[i+1])<<4 | hexVal(s[i+2])
		if v < 0x20 || v == 0x7f {
			return "", errors.New("control character in path")
		}
		b.WriteByte(v)
		i += 3
	}
	return b.String(), nil
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

func urlEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' || c == '_' || c == '.' || c == '~' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteByte(c)
			continue
		}
		const hex = "0123456789ABCDEF"
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0xf])
	}
	return b.String()
}

// contentEncodedMessage is the fixed error text for a refused encoded upstream response: it never
// carries upstream bytes, header values or the secret.
const contentEncodedMessage = "upstream response is content-encoded; refused"

// encodingTokens splits comma-separated header values into trimmed, non-empty tokens.
func encodingTokens(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, tok := range strings.Split(v, ",") {
			if tok = strings.TrimSpace(tok); tok != "" {
				out = append(out, tok)
			}
		}
	}
	return out
}

// refusesEncoding reports whether the broker must not look at the response body: the broker always
// asked for identity and SafeTransport disables transparent decompression, so any content encoding
// other than identity (a list such as "gzip, identity" counts as encoded) would put unscrubbed,
// possibly secret-bearing bytes in front of app JavaScript. Transfer encodings other than the
// chunked framing Go itself reports, or identity, are refused for the same reason.
func refusesEncoding(h http.Header, transferEncoding []string) bool {
	for _, tok := range encodingTokens(h.Values("Content-Encoding")) {
		if !strings.EqualFold(tok, "identity") {
			return true
		}
	}
	for _, tok := range encodingTokens(transferEncoding) {
		if !strings.EqualFold(tok, "identity") && !strings.EqualFold(tok, "chunked") {
			return true
		}
	}
	return false
}

// filterHeaders keeps only the response headers an app may observe; admin/session cookies and
// framing headers never reach the caller.
func filterHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for name, values := range h {
		if responseHeaderAllow[name] && len(values) > 0 {
			out[name] = values[0]
		}
	}
	return out
}

func isJSON(ctype string) bool {
	i := strings.Index(ctype, ";")
	if i >= 0 {
		ctype = ctype[:i]
	}
	ctype = strings.ToLower(strings.TrimSpace(ctype))
	return ctype == "application/json" || strings.HasSuffix(ctype, "+json")
}

// readLimited reads at most max bytes, reporting whether more data remained.
func readLimited(r io.Reader, max int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > max {
		return data[:max], true, nil
	}
	return data, false, nil
}

// textOrBase64 renders a non-JSON body as text, or notes binary payloads with a base64 form.
func textOrBase64(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	return "binary response (" + strconv.Itoa(len(data)) + " bytes, base64): " + base64.StdEncoding.EncodeToString(data)
}

// scrubBytes removes the injected credential and common wire encodings before serialization.
func scrubBytes(data, secret []byte) []byte {
	if len(secret) == 0 {
		return data
	}
	variants := []string{string(secret), base64.StdEncoding.EncodeToString(secret), base64.RawStdEncoding.EncodeToString(secret), base64.URLEncoding.EncodeToString(secret), base64.RawURLEncoding.EncodeToString(secret), hex.EncodeToString(secret), strings.ToUpper(hex.EncodeToString(secret)), url.QueryEscape(string(secret)), url.PathEscape(string(secret)), urlEncode(string(secret))}
	// Percent escapes are case-insensitive; both spellings occur in URLs.
	for _, encodedURL := range []string{url.QueryEscape(string(secret)), url.PathEscape(string(secret)), urlEncode(string(secret))} {
		b := []byte(encodedURL)
		for i := 0; i+2 < len(b); i++ {
			if b[i] == '%' {
				for j := i + 1; j <= i+2; j++ {
					if b[j] >= 'A' && b[j] <= 'F' {
						b[j] += 'a' - 'A'
					}
				}
				i += 2
			}
		}
		variants = append(variants, string(b))
	}
	// JSON serializers may escape credential characters before reflection.
	encoded, _ := json.Marshal(string(secret))
	if len(encoded) >= 2 {
		variants = append(variants, string(encoded[1:len(encoded)-1]))
	}
	// Longer encodings must be replaced before their substrings.
	sort.Slice(variants, func(i, j int) bool { return len(variants[i]) > len(variants[j]) })
	for _, v := range variants {
		if v != "" {
			data = bytes.ReplaceAll(data, []byte(v), []byte("[redacted]"))
		}
	}
	return data
}
func scrubHeaders(headers map[string]string, secret []byte) map[string]string {
	for k, v := range headers {
		headers[k] = string(scrubBytes([]byte(v), secret))
	}
	return headers
}
