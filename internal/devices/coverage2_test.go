package devices

import (
	"context"
	"crypto/ecdsa"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// Coverage tests for the device service and its routes: what the A-01/A-02 key and
// token rules reject, which failures are reported as problems versus internal errors,
// and that every rejection leaves the stored state unchanged. Existing files
// (devices_test.go, tokens/dpop/nonce tests) hold the happy paths; this file is the
// negative and DB-failure side.

const cov2Time = "2026-02-02T03:04:05Z" // store.FormatTime form, valid but not the fake clock

// cov2NextJTI hands out fresh proof JTIs; every admitted proof stays in the replay
// store, so helpers must never reuse one.
var cov2JTIs atomic.Uint64

func cov2NextJTI() string { return fmt.Sprintf("cov2-jti-%d", cov2JTIs.Add(1)) }

func cov2DB(t *testing.T) *sql.DB {
	t.Helper()
	return testutil.DB(t)
}

// cov2Trigger installs a RAISE(ABORT) trigger to make one storage write fail, and
// removes it again after the test.
func cov2Trigger(t *testing.T, db *sql.DB, name, ddl string) {
	t.Helper()
	if _, err := db.Exec(`CREATE TRIGGER ` + name + ` ` + ddl); err != nil {
		t.Fatalf("create trigger %s: %v", name, err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP TRIGGER IF EXISTS ` + name) })
}

// cov2ErrHas fails unless err mentions want.
func cov2ErrHas(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want it to contain %q", err, want)
	}
}

// cov2RawDevice inserts a devices row directly, bypassing the service so tests can
// store values the service itself would never write.
func cov2RawDevice(t *testing.T, db *sql.DB, id, features, createdAt string, lastSeen, revokedAt any) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO devices
		(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,features,status,created_at,last_seen_at,revoked_at)
		VALUES (?,'cov2','watchos',?,'{}','0.1.0',?,'active',?,?,?)`,
		id, "tp-"+id, features, createdAt, lastSeen, revokedAt)
	if err != nil {
		t.Fatalf("raw device %s: %v", id, err)
	}
}

// cov2App inserts one app row (grants reference it).
func cov2App(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at)
		VALUES (?,'org.example.'||?,'slug-'||?,'Cov2 App','active',?,?)`, id, id, id, cov2Time, cov2Time); err != nil {
		t.Fatalf("raw app %s: %v", id, err)
	}
}

// cov2Grant inserts an live grant for deviceID (revocation fan-out target).
func cov2Grant(t *testing.T, db *sql.DB, id, appID, deviceID string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO grants (id,app_id,device_id,capability,decision,constraints,expires_at,created_by,created_at,revoked_at)
		VALUES (?,?,?,'smush.storage','allow','{}',NULL,'cov2',?,NULL)`, id, appID, deviceID, cov2Time); err != nil {
		t.Fatalf("raw grant %s: %v", id, err)
	}
}

func TestCoverageNewDefaultsToWallClock(t *testing.T) {
	db := cov2DB(t)
	ctx := context.Background()
	svc := New(db, nil)
	if svc.IatSkew != IatSkew {
		t.Fatalf("IatSkew = %v, want the default %v", svc.IatSkew, IatSkew)
	}
	if svc.refreshLimit == nil {
		t.Fatal("refresh limiter not initialised")
	}
	// The default clock is exercised by any method that stamps time: revoke of an
	// unknown id must still map to NOT_FOUND rather than blow up.
	if err := svc.Revoke(ctx, "00000000-0000-0000-0000-000000000000"); problemCode(t, err) != httpx.CodeNotFound {
		t.Fatalf("Revoke(unknown) = %v, want NOT_FOUND", err)
	}
	deviceID, _, _ := seedDevice(t, svc, testKey(t))
	d, err := svc.Get(ctx, deviceID)
	if err != nil {
		t.Fatal(err)
	}
	if d.CreatedAt.IsZero() {
		t.Fatal("created_at not stamped by the default clock")
	}

	// The DPoP verifier has the same default-clock contract.
	dv := NewDPoP(db, nil)
	if dv.IatSkew != IatSkew || dv.Nonces == nil || dv.Nonces.Window() != NonceRotation {
		t.Fatalf("NewDPoP defaults: %+v", dv)
	}
	if n := dv.CurrentNonce(); n == "" {
		t.Fatal("CurrentNonce empty under the default clock")
	}
}

// TestCoverageCreateFromEnrollmentStorageFailures pins that a device row is only ever
// reported after the INSERT really landed (A-01: one key, one device).
func TestCoverageCreateFromEnrollmentStorageFailures(t *testing.T) {
	ctx := context.Background()
	key := testKey(t)
	jwk := string(jwkJSONRaw(t, key))
	tp := thumbprintOf(t, key)

	t.Run("insert blocked", func(t *testing.T) {
		db := cov2DB(t)
		svc := New(db, testutil.NewClock().Now)
		cov2Trigger(t, db, "cov2_no_device_insert", `BEFORE INSERT ON devices BEGIN SELECT RAISE(ABORT, 'cov2 device insert blocked'); END`)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := svc.CreateFromEnrollment(ctx, tx, "cov2", "watchos", jwk, tp, "0.1.0"); err == nil {
			t.Fatal("CreateFromEnrollment over a blocked insert succeeded")
		} else {
			cov2ErrHas(t, err, "devices: insert device")
		}
	})

	t.Run("one thumbprint is one device", func(t *testing.T) {
		db := cov2DB(t)
		svc := New(db, testutil.NewClock().Now)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := svc.CreateFromEnrollment(ctx, tx, "first", "watchos", jwk, tp, "0.1.0"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateFromEnrollment(ctx, tx, "second", "watchos", jwk, tp, "0.1.0"); err == nil {
			t.Fatal("re-enrolling the same public key was accepted")
		}
	})
}

// TestCoverageIssueTokensRefusesIneligibleDevices (A-02): tokens are only ever issued
// to an active device whose stored key matches the thumbprint handed in.
func TestCoverageIssueTokensRefusesIneligibleDevices(t *testing.T) {
	ctx := context.Background()
	key := testKey(t)

	t.Run("unknown device", func(t *testing.T) {
		db := cov2DB(t)
		svc := New(db, testutil.NewClock().Now)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, _, err = svc.IssueTokens(ctx, tx, "00000000-0000-0000-0000-000000000000", "tp")
		if err != sql.ErrNoRows {
			t.Fatalf("IssueTokens(unknown) = %v, want the lookup error to surface", err)
		}
	})

	t.Run("revoked device and mismatched key", func(t *testing.T) {
		db := cov2DB(t)
		svc := New(db, testutil.NewClock().Now)
		deviceID, _, _ := seedDevice(t, svc, key)
		tp := thumbprintOf(t, key)
		if _, err := db.Exec(`UPDATE devices SET status='revoked' WHERE id=?`, deviceID); err != nil {
			t.Fatal(err)
		}
		for name, thumb := range map[string]string{"inactive device": tp, "wrong key": "tp-other"} {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = svc.IssueTokens(ctx, tx, deviceID, thumb)
			_ = tx.Rollback()
			if err == nil || problemCode(t, err) != httpx.CodeDenied {
				t.Fatalf("IssueTokens (%s) = %v, want DENIED", name, err)
			}
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=? AND revoked_at IS NULL`, deviceID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Fatalf("token rows = %d, want the pre-existing pair only (refusal must not issue)", n)
		}
	})

	t.Run("token insert blocked", func(t *testing.T) {
		db := cov2DB(t)
		svc := New(db, testutil.NewClock().Now)
		deviceID, _, _ := seedDevice(t, svc, key)
		cov2Trigger(t, db, "cov2_no_token_insert", `BEFORE INSERT ON device_tokens BEGIN SELECT RAISE(ABORT, 'cov2 token insert blocked'); END`)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, _, err = svc.IssueTokens(ctx, tx, deviceID, thumbprintOf(t, key))
		cov2ErrHas(t, err, "devices: insert token")
	})
}

// cov2AuthRequest builds a device-authenticated request for the tests below.
func cov2AuthRequest(t *testing.T, key *ecdsa.PrivateKey, clk *testutil.Clock, accessToken, method, reqURL string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, reqURL, nil)
	if accessToken != "" {
		r.Header.Set("Authorization", "DPoP "+accessToken)
	}
	c := proofClaims{JTI: cov2NextJTI(), HTM: method, HTU: reqURL, Iat: clk.Now().Unix()}
	if accessToken != "" {
		c.Ath = athOf(accessToken)
	}
	r.Header.Set("DPoP", buildProof(t, key, c))
	return r
}

// TestCoverageAuthenticateRequestRejections covers the header, token-format and
// token-state branches of AuthenticateRequest (AC-03: expired, wrong-key and revoked
// requests are denied on every request).
func TestCoverageAuthenticateRequestRejections(t *testing.T) {
	db := cov2DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	deviceID, access, _ := seedDevice(t, svc, key)
	const reqURL = "http://127.0.0.1:9999/api/v1/devices"

	auth := func(r *http.Request) {
		t.Helper()
		a, err := svc.AuthenticateRequest(r)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got (%v, %v), want an UNAUTHENTICATED problem", a, err)
		}
	}

	t.Run("empty bearer prefix", func(t *testing.T) {
		r := httptest.NewRequest("GET", reqURL, nil)
		r.Header.Set("Authorization", "DPoP ")
		auth(r)
	})
	t.Run("other authorization scheme", func(t *testing.T) {
		r := httptest.NewRequest("GET", reqURL, nil)
		r.Header.Set("Authorization", "Bearer not-a-smush-token")
		a, err := svc.AuthenticateRequest(r)
		if a != nil || err != nil {
			t.Fatalf("got (%v, %v), want (nil, nil) for a non-DPoP scheme", a, err)
		}
	})
	t.Run("malformed access token with a valid proof", func(t *testing.T) {
		r := cov2AuthRequest(t, key, clk, AccessPrefix+"tooShort", "GET", reqURL)
		r.Header.Set("Authorization", "DPoP "+AccessPrefix+"tooShort")
		c := proofClaims{JTI: "cov2-malformed", HTM: "GET", HTU: reqURL, Iat: clk.Now().Unix(), Ath: athOf(AccessPrefix + "tooShort")}
		r.Header.Set("DPoP", buildProof(t, key, c))
		auth(r)
	})
	t.Run("unreadable expiry column", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE device_tokens SET expires_at='nonsense' WHERE device_id=? AND kind='access'`, deviceID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`UPDATE device_tokens SET expires_at=? WHERE device_id=? AND kind='access'`, cov2Time, deviceID); err != nil {
				t.Fatal(err)
			}
		}()
		if _, err := svc.AuthenticateRequest(cov2AuthRequest(t, key, clk, access, "GET", reqURL)); err == nil || !strings.Contains(err.Error(), "bad time") {
			// A corrupt expiry is a storage fault, not a client denial: the caller
			// must not be able to read it as "your token is invalid".
			t.Fatalf("AuthenticateRequest with an unreadable expiry = %v, want the parse error", err)
		}
	})
	t.Run("device not active but token live", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE devices SET status='revoked' WHERE id=?`, deviceID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`UPDATE devices SET status='active', revoked_at=NULL WHERE id=?`, deviceID); err != nil {
				t.Fatal(err)
			}
		}()
		auth(cov2AuthRequest(t, key, clk, access, "GET", reqURL))
	})

	t.Run("client ip survives a portless remote addr", func(t *testing.T) {
		r := cov2AuthRequest(t, key, clk, access, "GET", reqURL)
		r.RemoteAddr = "gateway.example" // no :port to split
		a, err := svc.AuthenticateRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		if a.ClientIP != "gateway.example" {
			t.Fatalf("ClientIP = %q, want the raw remote addr", a.ClientIP)
		}
	})

	t.Run("token lookup failure is an internal error", func(t *testing.T) {
		if _, err := db.Exec(`DROP TABLE device_tokens`); err != nil {
			t.Fatal(err)
		}
		_, err := svc.AuthenticateRequest(cov2AuthRequest(t, key, clk, access, "GET", reqURL))
		cov2ErrHas(t, err, "devices: look up access token")
		var p *httpx.Problem
		if httpxAsProblem(err, &p) {
			t.Fatalf("a storage failure reached the client as a %s problem", p.Code)
		}
	})
}

// TestCoverageTouchLastSeenIsBestEffort: a device-authenticated request must never
// fail because the presence stamp could not be written (devices.go touchLastSeen).
func TestCoverageTouchLastSeenIsBestEffort(t *testing.T) {
	db := cov2DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	key := testKey(t)
	deviceID, _, _ := seedDevice(t, svc, key)
	clk := testutil.NewClock()
	now := clk.Now()

	svc.touchLastSeen(ctx, "00000000-0000-0000-0000-000000000000", now) // unknown device: silent

	if _, err := db.Exec(`UPDATE devices SET last_seen_at='nonsense' WHERE id=?`, deviceID); err != nil {
		t.Fatal(err)
	}
	svc.touchLastSeen(ctx, deviceID, now) // unreadable stamp: treated as never seen
	var seen string
	if err := db.QueryRow(`SELECT last_seen_at FROM devices WHERE id=?`, deviceID).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if seen != now.UTC().Format("2006-01-02T15:04:05Z") {
		t.Fatalf("last_seen_at = %q, want the new stamp after an unreadable one", seen)
	}

	cov2Trigger(t, db, "cov2_no_seen_update", `BEFORE UPDATE ON devices BEGIN SELECT RAISE(ABORT, 'cov2 seen update blocked'); END`)
	svc.touchLastSeen(ctx, deviceID, now) // must not panic, must not return an error
}

// TestCoverageDeviceRowDecodeFailures: rows the service never writes (corrupt feature
// report, unparseable timestamps) surface as errors, not as half-decoded devices.
func TestCoverageDeviceRowDecodeFailures(t *testing.T) {
	db := cov2DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()

	for _, tc := range []struct {
		name, id, features, created string
		lastSeen, revoked           any
		want                        string
	}{
		{"features not JSON", "cov2-feat", "not-json", cov2Time, nil, nil, "features is not valid JSON"},
		{"created_at unreadable", "cov2-created", "{}", "yesterday", nil, nil, "bad time"},
		{"last_seen_at unreadable", "cov2-seen", "{}", cov2Time, "yesterday", nil, "bad time"},
		{"revoked_at unreadable", "cov2-rev", "{}", cov2Time, nil, "yesterday", "bad time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cov2RawDevice(t, db, tc.id, tc.features, tc.created, tc.lastSeen, tc.revoked)
			defer func() {
				if _, err := db.Exec(`DELETE FROM devices WHERE id=?`, tc.id); err != nil {
					t.Fatal(err)
				}
			}()
			_, err := svc.List(ctx)
			cov2ErrHas(t, err, tc.want)
			_, gerr := svc.Get(ctx, tc.id)
			cov2ErrHas(t, gerr, tc.want)
		})
	}
}

// TestCoverageListAndGetStorageFailures: a broken devices table is an internal error
// on both reads, and the routes pass it through instead of answering with an empty
// page.
func TestCoverageListAndGetStorageFailures(t *testing.T) {
	db := cov2DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	srv := newTestServer(t, svc, testAdminActor(t))
	noAuth := newTestServer(t, svc, nil)

	if _, err := db.Exec(`DROP TABLE devices`); err != nil {
		t.Fatal(err)
	}
	_, err := svc.List(ctx)
	cov2ErrHas(t, err, "devices: list:")
	_, err = svc.Get(ctx, "anything")
	cov2ErrHas(t, err, "devices: get:")

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/devices"},
		{http.MethodGet, "/api/v1/devices/cov2"},
	} {
		status, _, _ := doJSON(t, tc.method, srv.URL+tc.path, nil, nil)
		if status < 500 {
			t.Fatalf("%s %s = %d, want a server error, not a client answer", tc.method, tc.path, status)
		}
	}

	// Defense in depth: the handlers refuse a request whose context carries no admin
	// actor even though the api middleware already enforces Route.Auth.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/devices"},
		{http.MethodGet, "/api/v1/devices/cov2"},
		{http.MethodPost, "/api/v1/devices/cov2/revoke"},
	} {
		status, _, code := doJSON(t, tc.method, noAuth.URL+tc.path, map[string]any{"confirm": true}, nil)
		if status != http.StatusUnauthorized || code != httpx.CodeUnauthenticated {
			t.Fatalf("%s %s = %d/%s, want 401 UNAUTHENTICATED", tc.method, tc.path, status, code)
		}
	}
}

// TestCoverageRevokeStorageFailures: revocation is one transaction, so any failing
// step leaves the device active with its grants and tokens intact (A-02: a device
// that cannot be revoked must never end up half-revoked).
func TestCoverageRevokeStorageFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, trigger, want string }{
		{"device row", "cov2_no_dev_upd", "devices: revoke:"},
		{"grant tombstones", "cov2_no_tombstone", "devices: record grant revocations:"},
		{"grant revocation", "cov2_no_grant_upd", "devices: revoke grants:"},
		{"token revocation", "cov2_no_tok_upd", "devices: revoke tokens:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := cov2DB(t)
			svc := New(db, testutil.NewClock().Now)
			deviceID, _, _ := seedDevice(t, svc, testKey(t))
			cov2App(t, db, "cov2-app")
			cov2Grant(t, db, "cov2-grant", "cov2-app", deviceID)

			ddl := map[string]string{
				"cov2_no_dev_upd":   `BEFORE UPDATE ON devices BEGIN SELECT RAISE(ABORT, 'cov2 device update blocked'); END`,
				"cov2_no_tombstone": `BEFORE INSERT ON grant_revocations BEGIN SELECT RAISE(ABORT, 'cov2 tombstone blocked'); END`,
				"cov2_no_grant_upd": `BEFORE UPDATE ON grants BEGIN SELECT RAISE(ABORT, 'cov2 grant update blocked'); END`,
				"cov2_no_tok_upd":   `BEFORE UPDATE ON device_tokens BEGIN SELECT RAISE(ABORT, 'cov2 token update blocked'); END`,
			}[tc.trigger]
			cov2Trigger(t, db, tc.trigger, ddl)

			err := svc.Revoke(ctx, deviceID)
			cov2ErrHas(t, err, tc.want)

			var status string
			var liveGrants, liveTokens int
			if err := db.QueryRow(`SELECT status FROM devices WHERE id=?`, deviceID).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT count(*) FROM grants WHERE device_id=? AND revoked_at IS NULL`, deviceID).Scan(&liveGrants); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=? AND revoked_at IS NULL`, deviceID).Scan(&liveTokens); err != nil {
				t.Fatal(err)
			}
			if status != "active" || liveGrants != 1 || liveTokens != 2 {
				t.Fatalf("failed revoke left status=%q liveGrants=%d liveTokens=%d, want the transaction rolled back", status, liveGrants, liveTokens)
			}
		})
	}
}

// TestCoverageRevokeRecordsAdminActor (A-02 / audit): the revocation trail names who
// pulled the plug, and revoking twice is an idempotent no-op, not a conflict.
func TestCoverageRevokeRecordsAdminActorAndIsIdempotent(t *testing.T) {
	db := cov2DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	deviceID, _, _ := seedDevice(t, svc, testKey(t))
	cov2App(t, db, "cov2-app")
	cov2Grant(t, db, "cov2-grant", "cov2-app", deviceID)

	ctx = httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-cov2", Scopes: []string{"admin"}})
	if err := svc.Revoke(ctx, deviceID); err != nil {
		t.Fatal(err)
	}
	var by string
	if err := db.QueryRow(`SELECT revoked_by FROM grant_revocations WHERE grant_id='cov2-grant'`).Scan(&by); err != nil {
		t.Fatal(err)
	}
	if by != "admin-cov2" {
		t.Fatalf("revoked_by = %q, want the acting admin", by)
	}
	if err := svc.Revoke(ctx, deviceID); err != nil {
		t.Fatalf("second Revoke = %v, want an idempotent no-op", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM grant_revocations WHERE grant_id='cov2-grant'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("tombstones = %d, want exactly one for an idempotent re-revoke", n)
	}
}

// TestCoverageRevokeRouteRejectsUnconfirmedAndMalformedBodies: /devices/{id}/revoke
// requires an explicit confirmation (no accidental wipe from a stray POST) and a
// single JSON object.
func TestCoverageRevokeRouteRejectsUnconfirmedAndMalformedBodies(t *testing.T) {
	db := cov2DB(t)
	svc := New(db, testutil.NewClock().Now)
	deviceID, _, _ := seedDevice(t, svc, testKey(t))
	srv := newTestServer(t, svc, testAdminActor(t))
	revokeURL := srv.URL + "/api/v1/devices/" + deviceID + "/revoke"

	for _, body := range []any{map[string]any{"confirm": false}, map[string]any{"yes": true}, map[string]any{}} {
		status, _, code := doJSON(t, http.MethodPost, revokeURL, body, nil)
		if status != http.StatusBadRequest || code != httpx.CodeInvalidArgument {
			t.Fatalf("body %v -> %d/%s, want 400 INVALID_ARGUMENT", body, status, code)
		}
	}
	status, _, code := doJSON(t, http.MethodPost, revokeURL, "not json", nil)
	if status != http.StatusBadRequest || code != httpx.CodeInvalidArgument {
		t.Fatalf("malformed body -> %d/%s, want 400 INVALID_ARGUMENT", status, code)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=? AND revoked_at IS NULL`, deviceID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("live tokens = %d, want a rejected revoke to leave the device alone", n)
	}
}

// TestCoverageValidateTokenFormat: opaque tokens are accepted on shape alone before
// any database read, and nothing else hashes to a storage row (A-02).
func TestCoverageValidateTokenFormat(t *testing.T) {
	const body = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // 43 chars = 32 bytes
	t.Run("wrong prefix", func(t *testing.T) {
		_, err := validateTokenFormat(AccessPrefix+body, RefreshPrefix)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v, want UNAUTHENTICATED", err)
		}
	})
	t.Run("not base64url", func(t *testing.T) {
		for _, tok := range []string{RefreshPrefix + "!!!" + body[3:], RefreshPrefix + base64.StdEncoding.EncodeToString(make([]byte, 32))} {
			if _, err := validateTokenFormat(tok, RefreshPrefix); err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
				t.Fatalf("%s -> %v, want UNAUTHENTICATED", tok[:20], err)
			}
		}
	})
	t.Run("wrong length", func(t *testing.T) {
		_, err := validateTokenFormat(RefreshPrefix+"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", RefreshPrefix)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v, want UNAUTHENTICATED", err)
		}
	})
	t.Run("well formed", func(t *testing.T) {
		h, err := validateTokenFormat(RefreshPrefix+body, RefreshPrefix)
		if err != nil {
			t.Fatal(err)
		}
		if h != tokenHash(RefreshPrefix+body) {
			t.Fatal("returned hash is not the storage hash of the token")
		}
	})
}

// TestCoverageReplayStoreStorageFailures: the replay store fails closed — a store it
// cannot read or write never admits a proof, and purging reports the failure instead
// of pretending rows were dropped (M3-001).
func TestCoverageReplayStoreStorageFailures(t *testing.T) {
	ctx := context.Background()
	clk := testutil.NewClock()
	now := clk.Now()

	t.Run("count blocked", func(t *testing.T) {
		db := cov2DB(t)
		if _, err := db.Exec(`DROP TABLE dpop_jti`); err != nil {
			t.Fatal(err)
		}
		cov2ErrHas(t, admitJTI(ctx, db, now, "jti", 10), "devices: count replay rows")
		cov2ErrHas(t, PurgeJTI(ctx, db, now), "devices: purge jti")
	})

	t.Run("insert blocked", func(t *testing.T) {
		db := cov2DB(t)
		cov2Trigger(t, db, "cov2_no_jti", `BEFORE INSERT ON dpop_jti BEGIN SELECT RAISE(ABORT, 'cov2 jti blocked'); END`)
		cov2ErrHas(t, admitJTI(ctx, db, now, "jti", 10), "devices: record jti")
	})

	t.Run("purge blocks on the replay table", func(t *testing.T) {
		db := cov2DB(t)
		if err := admitJTI(ctx, db, now, "keep", 10); err != nil {
			t.Fatal(err)
		}
		cov2Trigger(t, db, "cov2_no_jti_del", `BEFORE DELETE ON dpop_jti BEGIN SELECT RAISE(ABORT, 'cov2 jti delete blocked'); END`)
		cov2ErrHas(t, PurgeJTI(ctx, db, now.Add(time.Hour)), "devices: purge jti")
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM dpop_jti`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d (err %v), want the failed purge to leave the entry", n, err)
		}
	})
}
