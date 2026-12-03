package providers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// loopbackOpts is the operator opt-in required to talk plain http to a loopback test server while
// a Vault secret is attached (M1-R-017).
var loopbackOpts = map[string]any{"allowPrivate": true}

func code(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return ""
	}
	p, ok := err.(*httpx.Problem)
	if !ok {
		t.Fatalf("error %v is not a *httpx.Problem", err)
	}
	return p.Code
}

// TestPlainHTTPWithSecretRefused covers the M1-R-017 registration matrix: the credential may only
// travel unencrypted to an endpoint the operator explicitly marked as private/loopback.
func TestPlainHTTPWithSecretRefused(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, nil)
	ctx := context.Background()
	const secret = "vault"
	for _, tc := range []struct {
		name    string
		base    string
		opts    map[string]any
		secret  string
		wantOK  bool
		wantSub string
	}{
		{"public host no opt-in", "http://api.example.com", nil, secret, false, "https"},
		{"public host with opt-in", "http://api.example.com", loopbackOpts, secret, false, "not a loopback or private address"},
		{"public ip literal with opt-in", "http://93.184.216.34", loopbackOpts, secret, false, "not a loopback or private address"},
		{"link-local metadata with opt-in", "http://169.254.169.254", loopbackOpts, secret, false, "not a loopback or private address"},
		{"cgnat with opt-in", "http://100.100.100.200", loopbackOpts, secret, false, "not a loopback or private address"},
		{"loopback name", "http://localhost:9001", loopbackOpts, secret, true, ""},
		{"loopback ip", "http://127.0.0.1:9002", loopbackOpts, secret, true, ""},
		{"loopback ip v6", "http://[::1]:9003", loopbackOpts, secret, true, ""},
		{"rfc1918", "http://10.0.0.5", loopbackOpts, secret, true, ""},
		{"ula", "http://[fd00::5]", loopbackOpts, secret, true, ""},
		{"loopback without opt-in", "http://127.0.0.1:9004", nil, secret, false, "must use https"},
		{"https anywhere", "https://api.example.com", nil, secret, true, ""},
		{"https private without opt-in", "https://10.0.0.5", nil, secret, true, ""},
		{"plain http without secret", "http://api.example.com", nil, "", true, ""},
	} {
		p := Provider{Alias: "llm", Kind: "llm", Driver: "openai", BaseURL: tc.base, Model: "m", SecretName: tc.secret, Options: tc.opts}
		err := reg.Upsert(ctx, p)
		if tc.wantOK {
			if err != nil {
				t.Errorf("%s: rejected: %v", tc.name, err)
				continue
			}
			got, err := reg.Get(ctx, "llm")
			if err != nil {
				t.Fatal(err)
			}
			if tc.secret == "" && got.BaseURL == "" {
				t.Errorf("%s: base url not stored", tc.name)
			}
			continue
		}
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Errorf("%s: want INVALID_ARGUMENT, got %v", tc.name, err)
			continue
		}
		if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: message %q lacks %q", tc.name, err.Error(), tc.wantSub)
		}
	}
}

// TestFakeDriverUnaffectedByTransportPolicy: the stub driver performs no network I/O, so it keeps
// working with a secret alias and without any base URL.
func TestFakeDriverUnaffectedByTransportPolicy(t *testing.T) {
	reg := NewRegistry(testutil.DB(t), nil)
	if e := reg.Upsert(context.Background(), Provider{Alias: "stub", Kind: "llm", Driver: "fake", Model: "m", SecretName: "vault"}); e != nil {
		t.Fatal(e)
	}
}

// recordingRT records that an outbound request was attempted and fails it without touching the
// network, so the tests below never dial out.
type recordingRT struct{ calls int }

func (r *recordingRT) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls++
	return nil, errors.New("synthetic dial failure")
}

// countingResolver counts Vault lookups so a refused request can be proven not to have attached a
// credential.
type countingResolver struct{ calls int }

func (c *countingResolver) Resolve(context.Context, string) ([]byte, error) {
	c.calls++
	return []byte("fake-secret-value"), nil
}

// TestRequestTimeRefusalOfLegacyRow closes the second half of M1-R-017: a row that predates the
// policy (or was written straight into the database) must never carry the credential, and the
// policy must be applied before the secret is even resolved.
func TestRequestTimeRefusalOfLegacyRow(t *testing.T) {
	db := testutil.DB(t)
	row := func(id, alias, baseURL, secret, options string) {
		_, e := db.Exec(`INSERT INTO providers(id,alias,kind,driver,base_url,model,secret_name,options,created_at,updated_at)
VALUES(?,?, 'llm', 'openai', ?, ?, ?, ?, 'now', 'now')`, id, alias, baseURL, "m", secret, options)
		if e != nil {
			t.Fatal(e)
		}
	}
	row("p1", "public", "http://api.example.com/v1", "vault", `{}`)
	row("p2", "private", "http://10.0.0.7/v1", "vault", `{"allowPrivate":true}`)

	rt := &recordingRT{}
	secrets := &countingResolver{}
	s := Service{Reg: NewRegistry(db, nil), Secrets: secrets, HTTP: func(Provider) *http.Client {
		return &http.Client{Transport: rt}
	}}
	_, err := s.Chat(context.Background(), "public", ChatRequest{})
	if got := code(t, err); got != httpx.CodeDenied {
		t.Errorf("legacy public http row: want DENIED, got %v", err)
	}
	if rt.calls != 0 || secrets.calls != 0 {
		t.Fatalf("refused request attempted %d outbound calls with %d credential lookups", rt.calls, secrets.calls)
	}
	// The private row is policy-legal, so the request is attempted; the synthetic transport makes it
	// fail as UNAVAILABLE rather than reaching a network.
	_, err = s.Chat(context.Background(), "private", ChatRequest{})
	if got := code(t, err); got != httpx.CodeUnavailable {
		t.Errorf("private http row: want UNAVAILABLE, got %v", err)
	}
	if rt.calls != 1 || secrets.calls != 1 {
		t.Fatalf("allowed request attempted %d outbound calls with %d credential lookups, want 1 and 1", rt.calls, secrets.calls)
	}
}

// TestCheckSecretTransportDirectly pins the helper for the cases a registration round-trip hides.
func TestCheckSecretTransportDirectly(t *testing.T) {
	for _, tc := range []struct {
		base   string
		secret string
		opts   map[string]any
		ok     bool
	}{
		{"https://x.example/v1", "s", nil, true},
		{"http://x.example/v1", "", nil, true},
		{"http://x.example/v1", "s", nil, false},
		{"http://x.example/v1", "s", map[string]any{"allowPrivate": "true"}, false}, // wrong type is not an opt-in
		{"http://127.0.0.1:1/v1", "s", loopbackOpts, true},
		{"http://[::ffff:127.0.0.1]:1/v1", "s", loopbackOpts, true},
		{"http://LOCALHOST/v1", "s", loopbackOpts, true},
		{"http://0.0.0.0/v1", "s", loopbackOpts, false},
		{"http://[fe80::1]/v1", "s", loopbackOpts, false},
		{"http://[ff02::1]/v1", "s", loopbackOpts, false},
		{"", "s", loopbackOpts, true},
	} {
		err := checkSecretTransport(tc.base, tc.secret, tc.opts, httpx.CodeDenied)
		if tc.ok && err != nil {
			t.Errorf("%s: unexpected refusal %v", tc.base, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: accepted", tc.base)
		}
	}
}
