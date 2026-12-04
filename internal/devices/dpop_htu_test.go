package devices

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// TestVerifyProofEscapedPath (RR8-001): a proof signed for a path carrying an
// escaped reserved character (%2F) verifies against the request whose path
// arrives escaped, and the decoded form of the same path is a different
// resource that must not verify.
func TestVerifyProofEscapedPath(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	r := httptest.NewRequest("POST", "http://smush.example/api/v1/apps/x%2Fy/install", nil)
	requestURL := RequestURL(r, false)
	if requestURL != "http://smush.example/api/v1/apps/x%2Fy/install" {
		t.Fatalf("RequestURL = %q", requestURL)
	}

	// The client signs exactly what RequestURL reports.
	proof := buildProof(t, key, proofClaims{
		JTI: "jti-esc-1", HTM: "POST", HTU: "http://smush.example/api/v1/apps/x%2Fy/install", Iat: now.Unix(),
	})
	if _, err := VerifyProof(ctx, db, now, proof, "POST", requestURL, ""); err != nil {
		t.Fatalf("escaped-path proof rejected: %v", err)
	}

	// A proof signed for the decoded path is not the same resource.
	bad := buildProof(t, key, proofClaims{
		JTI: "jti-esc-2", HTM: "POST", HTU: "http://smush.example/api/v1/apps/x/y/install", Iat: now.Unix(),
	})
	_, err := VerifyProof(ctx, db, now, bad, "POST", requestURL, "")
	if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for decoded-vs-escaped htu, got %v", err)
	}

	// And the reverse: a proof signed escaped must not be accepted for a request
	// whose path really is two segments.
	r2 := httptest.NewRequest("POST", "http://smush.example/api/v1/apps/x/y/install", nil)
	_, err = VerifyProof(ctx, db, now, buildProof(t, key, proofClaims{
		JTI: "jti-esc-3", HTM: "POST", HTU: "http://smush.example/api/v1/apps/x%2Fy/install", Iat: now.Unix(),
	}), "POST", RequestURL(r2, false), "")
	if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for escaped proof against decoded request, got %v", err)
	}

	// End to end over a real connection: net/http parses the request line into
	// Path + RawPath exactly as above, so a client that signs the escaped URL it
	// sends verifies against RequestURL on the server side.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if _, verr := VerifyProof(req.Context(), db, now, req.Header.Get("DPoP"), req.Method, RequestURL(req, false), ""); verr != nil {
			http.Error(w, verr.Error(), http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	for i, tc := range []struct {
		path string
		want string
	}{{"/api/v1/apps/x%2Fy/install", "ok"}, {"/api/v1/apps/x/y/install", "ok"}} {
		req, rerr := http.NewRequest("POST", srv.URL+tc.path, nil)
		if rerr != nil {
			t.Fatal(rerr)
		}
		// The proof is signed for the URL as it goes on the wire.
		req.Header.Set("DPoP", buildProof(t, key, proofClaims{
			JTI: fmt.Sprintf("jti-esc-wire-%d", i), HTM: "POST",
			HTU: "http://" + req.URL.Host + tc.path, Iat: now.Unix(),
		}))
		resp, rerr := srv.Client().Do(req)
		if rerr != nil {
			t.Fatal(rerr)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if got := strings.TrimSpace(string(body)); got != tc.want {
			t.Fatalf("%s: got %q, want %q (status %d)", tc.path, got, tc.want, resp.StatusCode)
		}
	}
}
