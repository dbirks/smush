package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
)

type Client struct {
	BaseURL, Token string
	HTTP           *http.Client
}

// maxServerRedirects bounds redirect chains for CLI requests (M8-001). Go's own
// limit of 10 only applies to the default CheckRedirect, so a custom policy has
// to count hops itself.
const maxServerRedirects = 10

// lookupLoopbackHost resolves a hostname for the loopback-only HTTP exception. It
// is a variable so tests can pin the answer without touching /etc/hosts.
var lookupLoopbackHost = func(host string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupHost(ctx, host)
}

// cleartextPolicyError is the single operator-facing message for M8-001. Every
// rejection keeps the same INVALID_ARGUMENT code and the same remedy.
func cleartextPolicyError(host, reason string) error {
	if reason != "" {
		reason += "; "
	}
	return httpx.Errorf(httpx.CodeInvalidArgument,
		"refusing to send credentials over cleartext to %s; %suse https or a loopback address", host, reason)
}

// checkServerURL is the CLI's credential transport policy (M8-001) and the only
// place it is written. HTTPS is always acceptable; plain HTTP is acceptable only
// when the host is a literal loopback address, or the name "localhost" and every
// address it resolves to is loopback. Userinfo and non-http(s) schemes are always
// refused, because a mistyped --server must never put an admin token, a bootstrap
// token or a bundle on the wire in the clear.
func checkServerURL(u *url.URL) error {
	if u == nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "refusing to send credentials: no server URL; use https or a loopback address")
	}
	host := u.Hostname()
	scheme := strings.ToLower(u.Scheme)
	if host == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid server URL %q: missing host; use https or a loopback address", u.String())
	}
	if u.User != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument,
			"refusing to send credentials to %s: server URL must not contain userinfo; use https or a loopback address", host)
	}
	switch scheme {
	case "https":
		return nil
	case "http":
		return checkLoopbackHTTP(host)
	default:
		return httpx.Errorf(httpx.CodeInvalidArgument,
			"refusing to send credentials to %s: unsupported URL scheme %q; use https or a loopback address", host, u.Scheme)
	}
}

// checkLoopbackHTTP allows cleartext only for a destination that cannot leave the
// machine: a numeric loopback address, or "localhost" whose every answer is loopback.
func checkLoopbackHTTP(host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() {
			return nil
		}
		return cleartextPolicyError(host, "")
	}
	if !strings.EqualFold(host, "localhost") {
		return cleartextPolicyError(host, "")
	}
	addrs, err := lookupLoopbackHost(host)
	if err != nil {
		return cleartextPolicyError(host, fmt.Sprintf("cannot resolve localhost: %v", err))
	}
	if len(addrs) == 0 {
		return cleartextPolicyError(host, "localhost resolves to no addresses")
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil || !ip.IsLoopback() {
			return cleartextPolicyError(host, fmt.Sprintf("localhost resolves to non-loopback address %s", a))
		}
	}
	return nil
}

// credentialSafeClient copies base (or a default when none is set) and installs a
// CheckRedirect that re-applies the URL policy to every hop, so a server cannot
// bounce the CLI from https to cleartext or onto a remote host with the token still
// attached. The caller's transport, timeout and any inner policy are preserved.
func credentialSafeClient(base *http.Client) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: 10 * time.Second}
	}
	safe := *base
	inner := base.CheckRedirect
	safe.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxServerRedirects {
			return httpx.Errorf(httpx.CodeInvalidArgument, "too many redirects (%d)", len(via))
		}
		if err := checkServerURL(req.URL); err != nil {
			return err
		}
		if len(via) > 0 && strings.EqualFold(via[0].URL.Scheme, "https") && strings.EqualFold(req.URL.Scheme, "http") {
			return httpx.Errorf(httpx.CodeInvalidArgument,
				"refusing to send credentials over cleartext to %s: https to http downgrade; use https or a loopback address", req.URL.Hostname())
		}
		if inner != nil {
			return inner(req, via)
		}
		return nil
	}
	return &safe
}

func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+"/api/v1"+path, reader)
	if err != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid server URL: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		// M8-001: the policy is checked before the credential is attached.
		if err := checkServerURL(req.URL); err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := credentialSafeClient(c.HTTP).Do(req)
	if err != nil {
		// A refused redirect surfaces as a url.Error around our own Problem: report the
		// policy violation, do not downgrade it to "server unavailable" (M8-001).
		var p *httpx.Problem
		if errors.As(err, &p) {
			return p
		}
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return httpx.Errorf(httpx.CodeTimeout, "request timed out")
		}
		return httpx.Errorf(httpx.CodeUnavailable, "server unavailable; is `smush serve` running at %s?", c.BaseURL)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error *httpx.Problem `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope) == nil && envelope.Error != nil {
			return envelope.Error
		}
		return httpx.Errorf(httpx.CodeInternal, "server returned HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
func resolveToken(home string) (string, error) {
	if token := os.Getenv("SMUSH_TOKEN"); token != "" {
		return token, nil
	}
	p, err := config.ResolvePaths(home)
	if err != nil {
		return "", err
	}
	path := p.AdminTokenFile()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return "", httpx.Errorf(httpx.CodeForbidden, "token file permissions are too open; run chmod 600 %s", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	return strings.TrimSpace(string(b)), err
}
