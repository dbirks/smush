package vault

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// cov2Do invokes a route handler and reports the recorded status, body and returned error.
func cov2Do(t *testing.T, h httpx.HandlerFunc, method, target, pathValue, body string) (int, string, error) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if pathValue != "" {
		req.SetPathValue("name", pathValue)
	}
	rec := httptest.NewRecorder()
	err := h(rec, withAdmin(req))
	return rec.Code, rec.Body.String(), err
}

func TestHandleSetRequestValidation(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantCode  string // expected problem code; "" means the request is accepted
		wantName  string // secret name to read back when accepted
		wantPlain string // expected stored plaintext
	}{
		{name: "malformed-json", body: `{"name":`, wantCode: httpx.CodeInvalidArgument},
		{name: "not-an-object", body: `[1,2]`, wantCode: httpx.CodeInvalidArgument},
		{name: "trailing-data", body: `{"name":"a","value":"b"} {}`, wantCode: httpx.CodeInvalidArgument},
		{name: "unknown-field", body: `{"name":"a","value":"b","scope":"vault"}`, wantCode: httpx.CodeInvalidArgument},
		{name: "bad-base64", body: `{"name":"a","value":"!!!","encoding":"base64"}`, wantCode: httpx.CodeInvalidArgument},
		{name: "base64-of-empty", body: `{"name":"a","value":"","encoding":"base64"}`, wantCode: httpx.CodeInvalidArgument},
		{name: "unknown-encoding", body: `{"name":"a","value":"YQ==","encoding":"hex"}`, wantCode: httpx.CodeInvalidArgument},
		{name: "bad-name", body: `{"name":"UPPER","value":"x"}`, wantCode: httpx.CodeInvalidArgument},
		{name: "no-name", body: `{"value":"x"}`, wantCode: httpx.CodeInvalidArgument},
		{name: "oversize-value", body: `{"name":"a","value":"` + strings.Repeat("A", MaxValueSize+1) + `"}`, wantCode: httpx.CodeQuota},
		{name: "base64-ok", body: `{"name":"b64.key","value":"ZmFrZS12YWx1ZQ==","encoding":"base64"}`, wantName: "b64.key", wantPlain: "fake-value"},
		{name: "text-explicit", body: `{"name":"txt.key","value":"fake-text","encoding":"text"}`, wantName: "txt.key", wantPlain: "fake-text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := openTestVault(t)
			h := v.Routes()[1].Handler
			code, body, err := cov2Do(t, h, http.MethodPost, "/admin/secrets", "", tc.body)

			if tc.wantPlain != "" {
				if err != nil {
					t.Fatalf("handler: %v (body %s)", err, body)
				}
				if code != http.StatusCreated {
					t.Fatalf("status = %d, want 201", code)
				}
				if strings.Contains(body, tc.wantPlain) {
					t.Fatalf("response echoed the value: %s", body)
				}
				if got := string(mustResolve(t, v, tc.wantName)); got != tc.wantPlain {
					t.Fatalf("stored plaintext = %q, want %q", got, tc.wantPlain)
				}
				return
			}
			if errCode(err) != tc.wantCode {
				t.Fatalf("handler error = %v, want %s", err, tc.wantCode)
			}
			if body != "" {
				t.Fatalf("handler wrote a body before failing: %q", body)
			}
			rec := httptest.NewRecorder()
			req := withAdmin(httptest.NewRequest(http.MethodPost, "/admin/secrets", nil))
			httpx.WriteError(rec, req, err)
			if want := httpx.Status(tc.wantCode); rec.Code != want {
				t.Fatalf("rendered status = %d, want %d", rec.Code, want)
			}
			if n := cov2RowCount(t, v); n != 0 {
				t.Fatalf("rejected request stored %d rows", n)
			}
		})
	}
}

func TestHandleRevokeUnknownSecretRendersNotFound(t *testing.T) {
	v, _ := openTestVault(t)
	h := v.Routes()[2].Handler
	_, body, err := cov2Do(t, h, http.MethodPost, "/admin/secrets/nope/revoke", "nope", "")
	if errCode(err) != httpx.CodeNotFound {
		t.Fatalf("revoke unknown = %v, want NOT_FOUND", err)
	}
	if body != "" {
		t.Fatalf("handler wrote a body before failing: %q", body)
	}
	rec := httptest.NewRecorder()
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/admin/secrets/nope/revoke", nil))
	req.SetPathValue("name", "nope")
	httpx.WriteError(rec, req, err)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "nope") {
		t.Fatalf("body %q, want the NOT_FOUND message naming the secret", rec.Body.String())
	}
}

func TestHandleListRendersInternalWithoutLeakingSQL(t *testing.T) {
	v, _ := openTestVault(t)
	if _, err := v.Set(context.Background(), "leak.check", []byte("fake-leak-value")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`DROP TABLE secrets`); err != nil {
		t.Fatal(err)
	}
	_, body, err := cov2Do(t, v.Routes()[0].Handler, http.MethodGet, "/admin/secrets", "", "")
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("list with a missing table = %v, want INTERNAL", err)
	}
	if body != "" {
		t.Fatalf("list wrote a body before failing: %q", body)
	}
	rec := httptest.NewRecorder()
	req := withAdmin(httptest.NewRequest(http.MethodGet, "/admin/secrets", nil))
	httpx.WriteError(rec, req, err)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	got := rec.Body.String()
	for _, forbidden := range []string{"SELECT", "secrets", "no such table", "leak.check"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("error body leaked %q: %s", forbidden, got)
		}
	}
}
