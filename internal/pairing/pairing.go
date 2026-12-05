package pairing

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"

	"github.com/go-jose/go-jose/v4"
)

// TrustSource supplies the server trust root included in enrollment results.
// releases.Signer satisfies this interface via an adapter added later.
type TrustSource interface {
	TrustRoot(ctx context.Context) (any, error)
}

// Enrollment states (enrollments.state).
const (
	StatePending  = "pending"
	StateApproved = "approved"
	StateDenied   = "denied"
	StateRedeemed = "redeemed"
	StateExpired  = "expired"
)

// Enrollment timing and limits (A-02).
const (
	// EnrollmentTTL is how long an enrollment stays pending.
	EnrollmentTTL = 5 * time.Minute
	// PollInterval is the minimum time between polls.
	PollInterval = 5 * time.Second
	// MaxPendingEnrollments is the global cap on pending (unexpired) enrollments.
	MaxPendingEnrollments = 20
	// MaxEnrollmentsPerIP is the per-client-IP enrollment attempt rate per sliding
	// rateWindow; rejected attempts are counted too (M3-002).
	MaxEnrollmentsPerIP = 5
	// MaxGlobalEnrollmentsPerWindow is the global enrollment attempt rate per
	// sliding rateWindow across all clients (M3-002): it bounds the creation rate
	// even when no single client is close to its per-IP limit, so a distributed
	// flood cannot refill the pending slots window after window.
	MaxGlobalEnrollmentsPerWindow = 50
	// rateWindow is the sliding window for the enrollment attempt limits.
	rateWindow = 10 * time.Minute
	// rateBucketSize is the granularity of persisted global attempt buckets
	// (RR14-001). Because the boundary bucket curBucket-rateBucketCount overlaps
	// the start of rateWindow, queries include it (bucket >= curBucket-rateBucketCount)
	// so attempts never expire early and may count up to one bucket longer
	// (RR15-002), bounding live rows to rateBucketCount + 1.
	rateBucketSize  = time.Minute
	rateBucketCount = int64(rateWindow / rateBucketSize)

	// verificationHint tells the administrator how to approve the enrollment.
	verificationHint = "Run: smush pair <phrase> or approve in the console"
)

var validPlatforms = map[string]bool{
	"watchos": true, "ios": true, "android": true, "preview": true, "test": true,
}

// enrollment is one enrollments row.
type enrollment struct {
	ID             string
	DeviceCodeHash string
	PhraseHash     string
	PublicJWK      string
	JWKThumbprint  string
	Label          string
	Platform       string
	RuntimeVersion string
	ClientIP       string
	State          string
	DeviceID       string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	DecidedAt      time.Time
	DecidedBy      *string
	LastPollAt     *time.Time
}

// Service is the pairing enrollment state machine.
type Service struct {
	db      *sql.DB
	devices *devices.Service
	trust   TrustSource
	now     func() time.Time

	// TrustProxy lets RequestURL honour X-Forwarded-Proto on poll; set by the api
	// wiring when the server sits behind a trusted proxy.
	TrustProxy bool

	// The global limit persists in the control DB; the bounded per-IP limiter
	// is process-local and resets on restart.
	globalLimit int
	perIPLimit  *slidingLimiter
	verifyProof func(context.Context, *sql.DB, time.Time, string, string, string, string) (string, error)

	// lastPurge is when the lazy retention sweep (lazyPurge) last ran, from the
	// service clock; it throttles the sweep to lazyPurgeInterval per process
	// (RR8-002). Guarded by createMu.
	lastPurge time.Time

	createMu sync.Mutex
}

// New returns a pairing service. devices is the key-bound token issuer used at
// redemption; trust supplies the trust root; now is an injectable clock.
func New(db *sql.DB, deviceService *devices.Service, trust TrustSource, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		db:          db,
		devices:     deviceService,
		trust:       trust,
		now:         now,
		globalLimit: MaxGlobalEnrollmentsPerWindow,
		verifyProof: devices.VerifyProof,
		perIPLimit:  newSlidingLimiter(MaxEnrollmentsPerIP, rateWindow, rateLimitMaxKeys),
	}
}

// SetPerIPLimit overrides the per-client-IP enrollment attempt limit (M3-002,
// default MaxEnrollmentsPerIP per sliding rateWindow). It is for embedders and
// tests — e.g. the testserver, whose native test suites enroll many devices from
// a single loopback IP — and is NOT exposed in server config: values <= 0 keep
// the default, and the override is process-local (it replaces the in-memory
// limiter and persists nothing). Call it before the service starts serving
// requests.
func (s *Service) SetPerIPLimit(n int) {
	if n <= 0 {
		n = MaxEnrollmentsPerIP
	}
	s.perIPLimit = newSlidingLimiter(n, rateWindow, rateLimitMaxKeys)
}

// attemptBucket returns the fixed 1-minute UTC bucket key for t.
//
// RR15-003 (accepted): committed migration 009 uses SQLite integer division
// (truncating toward zero), so only pre-1970 (negative Unix) attempted_at
// values bucket differently from attemptBucket. The server never writes
// pre-1970 timestamps (time.Now and injected clocks are >= 1970).
func attemptBucket(t time.Time) int64 {
	sec := int64(rateBucketSize / time.Second)
	u := t.UTC().Unix()
	if u < 0 {
		return (u - sec + 1) / sec
	}
	return u / sec
}

// allowEnrollment applies the global and per-client-IP sliding-window attempt
// limits (M3-002) using the injected clock. It checks the global bucket sum
// before any write so an over-limit flood is rejected without adding rows or
// writing to pairing_attempts (RR14-001). It returns the QUOTA problem when
// either limit is exhausted.
func (s *Service) allowEnrollment(ctx context.Context, ip string, now time.Time) error {
	curBucket := attemptBucket(now)
	// Include the overlapping boundary bucket (curBucket - rateBucketCount) so
	// attempts never expire early; an attempt can count up to one extra bucket
	// (~rateBucketSize) longer (RR15-002).
	oldestBucket := curBucket - rateBucketCount

	// Fast read before taking a write lock or mutating the per-IP limiter: an
	// over-limit flood is rejected with zero DB writes and zero bucket growth.
	var count int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(attempts), 0) FROM pairing_attempts WHERE bucket >= ?`,
		oldestBucket).Scan(&count); err != nil {
		return fmt.Errorf("pairing: count enrollment attempts: %w", err)
	}
	if count >= int64(s.globalLimit) {
		return httpx.Errorf(httpx.CodeQuota, "too many enrollment attempts, slow down")
	}
	if !s.perIPLimit.Allow(ip, now) {
		return httpx.Errorf(httpx.CodeQuota, "too many enrollment attempts from this client")
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pairing: attempt conn: %w", err)
	}
	defer conn.Close()
	if err := beginImmediate(ctx, conn); err != nil {
		return store.MapError(fmt.Errorf("pairing: attempt begin: %w", err))
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()

	// Re-check inside BEGIN IMMEDIATE so concurrent Service instances on the
	// same DB cannot race past globalLimit.
	if err := conn.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(attempts), 0) FROM pairing_attempts WHERE bucket >= ?`,
		oldestBucket).Scan(&count); err != nil {
		return fmt.Errorf("pairing: count enrollment attempts: %w", err)
	}
	if count >= int64(s.globalLimit) {
		return httpx.Errorf(httpx.CodeQuota, "too many enrollment attempts, slow down")
	}

	if _, err := conn.ExecContext(ctx,
		`DELETE FROM pairing_attempts WHERE bucket < ?`, oldestBucket); err != nil {
		return fmt.Errorf("pairing: prune expired attempt buckets: %w", err)
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO pairing_attempts (bucket, attempts) VALUES (?, 1)
		 ON CONFLICT(bucket) DO UPDATE SET attempts = attempts + 1`,
		curBucket); err != nil {
		return fmt.Errorf("pairing: record enrollment attempt: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return fmt.Errorf("pairing: commit enrollment attempt: %w", err)
	}
	committed = true
	return nil
}

func beginImmediate(ctx context.Context, conn *sql.Conn) error {
	const attempts = 20
	var last error
	for attempt := 0; attempt < attempts; attempt++ {
		_, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`)
		if err == nil {
			return nil
		}
		last = err
		lower := strings.ToLower(err.Error())
		if !strings.Contains(lower, "database is locked") && !strings.Contains(lower, "database table is busy") {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return last
}

// p256JWK is the normalized enrollment JWK stored in the database.
type p256JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// parseEnrollmentJWK strictly validates the enrollment JWK: it must be a public EC
// P-256 key, on-curve, with no private part (d) or other parameters. Returns the
// normalized JWK JSON (kty/crv/x/y only) and the RFC 7638 thumbprint.
func parseEnrollmentJWK(raw json.RawMessage) (normalized []byte, thumbprint string, err error) {
	var jwk jose.JSONWebKey
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&jwk); err != nil {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid publicJwk: %v", err)
	}
	pub, ok := jwk.Key.(*ecdsa.PublicKey)
	if !ok {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "publicJwk must be a public EC P-256 key")
	}
	if pub.Curve != elliptic.P256() {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "publicJwk curve must be P-256")
	}
	if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "publicJwk point is not on the P-256 curve")
	}
	x := base64.RawURLEncoding.EncodeToString(pad32(pub.X.Bytes()))
	y := base64.RawURLEncoding.EncodeToString(pad32(pub.Y.Bytes()))
	thumbprint, err = devices.ThumbprintEC(x, y)
	if err != nil {
		return nil, "", err
	}
	normalized, err = json.Marshal(p256JWK{Kty: "EC", Crv: "P-256", X: x, Y: y})
	if err != nil {
		return nil, "", err
	}
	return normalized, thumbprint, nil
}

// pad32 left-pads a big.Int coordinate to 32 bytes (JWK x/y encoding).
func pad32(b []byte) []byte {
	if len(b) == 32 {
		return b
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

// CreateEnrollmentRequest is the POST /enrollments body.
type CreateEnrollmentRequest struct {
	PublicJWK      json.RawMessage `json:"publicJwk"`
	Label          string          `json:"label"`
	Platform       string          `json:"platform"`
	RuntimeVersion string          `json:"runtimeVersion"`
	Nonce          string          `json:"nonce"`
}

// CreateEnrollmentResponse is the POST /enrollments result. userPhrase and
// deviceCode are shown to the user exactly once and never logged.
type CreateEnrollmentResponse struct {
	EnrollmentID     string    `json:"enrollmentId"`
	DeviceCode       string    `json:"deviceCode"`
	UserPhrase       string    `json:"userPhrase"`
	ExpiresAt        time.Time `json:"expiresAt"`
	Interval         int       `json:"interval"`
	ServerID         string    `json:"serverId"`
	VerificationHint string    `json:"verificationHint"`
}

// CreateEnrollment starts an enrollment: validates the request, applies the global
// and per-IP rate limits, generates the opaque device code and user phrase, and
// stores only their sha256 hashes.
func (s *Service) CreateEnrollment(ctx context.Context, req CreateEnrollmentRequest, clientIP string) (*CreateEnrollmentResponse, error) {
	if len(req.Label) < 1 || len(req.Label) > 64 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "label must be 1-64 characters")
	}
	if len(req.RuntimeVersion) < 1 || len(req.RuntimeVersion) > 64 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "runtimeVersion must be 1-64 characters")
	}
	if !validPlatforms[req.Platform] {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "platform must be one of watchos, ios, android, preview, test")
	}
	if req.Nonce == "" || len(req.Nonce) > 256 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "nonce must be 1-256 characters")
	}
	jwkJSON, thumbprint, err := parseEnrollmentJWK(req.PublicJWK)
	if err != nil {
		return nil, err
	}

	now := s.now().UTC()
	s.createMu.Lock()
	defer s.createMu.Unlock()
	// Attempt limits first (M3-002): they count attempts over a sliding window,
	// not pending rows, so a flood cannot refill the pending slots repeatedly.
	s.lazyPurge(ctx, now)
	if err := s.allowEnrollment(ctx, clientIP, now); err != nil {
		return nil, err
	}
	// Bounded retention (RR8-002): finished rows are deleted once they are
	// EnrollmentRetention past expiry, so the table cannot grow without bound
	// across refill windows. Best effort and throttled; see lazyPurge.
	var pending int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM enrollments WHERE state = ? AND expires_at > ?`,
		StatePending, store.FormatTime(now)).Scan(&pending); err != nil {
		return nil, fmt.Errorf("pairing: count pending: %w", err)
	}
	if pending >= MaxPendingEnrollments {
		return nil, httpx.Errorf(httpx.CodeQuota, "too many pending enrollments")
	}

	var codeBytes [32]byte
	if _, err := rand.Read(codeBytes[:]); err != nil {
		return nil, fmt.Errorf("pairing: device code: %w", err)
	}
	deviceCode := base64.RawURLEncoding.EncodeToString(codeBytes[:])
	phrase, err := SamplePhrase()
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("pairing: enrollment id: %w", err)
	}
	expiresAt := now.Add(EnrollmentTTL)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO enrollments (id, device_code_hash, phrase_hash, public_jwk, jwk_thumbprint, label, platform,
		                           runtime_version, client_ip, state, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), sha256hex(deviceCode), PhraseHash(NormalizePhrase(phrase)), string(jwkJSON),
		thumbprint, req.Label, req.Platform, req.RuntimeVersion, clientIP, StatePending,
		store.FormatTime(now), store.FormatTime(expiresAt)); err != nil {
		return nil, fmt.Errorf("pairing: insert enrollment: %w", err)
	}
	serverID, err := store.EnsureServer(ctx, s.db, now)
	if err != nil {
		return nil, fmt.Errorf("pairing: server id: %w", err)
	}
	return &CreateEnrollmentResponse{
		EnrollmentID:     id.String(),
		DeviceCode:       deviceCode,
		UserPhrase:       phrase,
		ExpiresAt:        expiresAt,
		Interval:         int(PollInterval / time.Second),
		ServerID:         serverID,
		VerificationHint: verificationHint,
	}, nil
}

// PollOutcome is the soft result of a poll: authorization_pending, slow_down or
// approved (with the redeemed tokens).
type PollOutcome struct {
	State  string // authorization_pending | slow_down | approved
	Device string // approved only: device id
	Tokens *TokenResult
}

// TokenResult is the redeemed key-bound token pair returned on approval, plus the device id,
// server id and trust root the device must bind it to. Exported as a pure rename of the former
// package-private tokenResult, no behaviour change, so internal/api can pin its JSON tags
// against the EnrollmentPollResponse schema in api/openapi.json.
type TokenResult struct {
	DeviceID     string `json:"deviceId"`
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	TokenType    string `json:"tokenType"`
	ExpiresIn    int    `json:"expiresIn"`
	TrustRoot    any    `json:"trustRoot"`
	ServerID     string `json:"serverId"`
}

// Poll implements the device poll step. The DPoP proof must be signed by the
// enrollment key (thumbprint match). An unknown device code and an invalid or
// mismatched proof return the SAME public error after comparable processing —
// the proof is always verified before the code is looked up — so a client
// cannot use the response to confirm a code it suspects or has leaked
// (M3-003). A pending enrollment answers CONFLICT authorization_pending (or
// slow_down when polled too fast); an approved enrollment is redeemed exactly
// once, transactionally issuing the key-bound token pair; denied/expired/
// redeemed enrollments are rejected.
func (s *Service) Poll(ctx context.Context, deviceCode, proof, method, htu string) (*PollOutcome, error) {
	now := s.now().UTC()
	// Verify the proof first (M3-003): every poll, known code or not, pays the
	// same proof verification before the answer is chosen.
	thumbprint, proofErr := s.verifyProof(ctx, s.db, now, proof, method, htu, "")
	if _, ok := devices.NonceChallenge(proofErr); ok {
		return nil, proofErr
	}
	enr, err := s.getEnrollmentByCode(ctx, sha256hex(deviceCode))
	unknown := errors.Is(err, sql.ErrNoRows)
	if err != nil && !unknown {
		return nil, fmt.Errorf("pairing: look up enrollment: %w", err)
	}
	// A fixed dummy thumbprint makes unknown codes take the same comparison
	// path as a known enrollment, even when proof verification failed.
	expected := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if !unknown {
		expected = enr.JWKThumbprint
	}
	match := subtle.ConstantTimeCompare([]byte(thumbprint), []byte(expected))
	if unknown || proofErr != nil || match != 1 {
		return nil, invalidPoll()
	}

	switch enr.State {
	case StatePending:
		if !now.Before(enr.ExpiresAt) {
			s.markExpired(ctx, enr.ID)
			return nil, expiredToken()
		}
		if enr.LastPollAt != nil && now.Sub(*enr.LastPollAt) < PollInterval {
			return &PollOutcome{State: "slow_down"}, nil
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE enrollments SET last_poll_at = ? WHERE id = ? AND state = ?`,
			store.FormatTime(now), enr.ID, StatePending); err != nil {
			return nil, fmt.Errorf("pairing: record poll: %w", err)
		}
		return &PollOutcome{State: "authorization_pending"}, nil

	case StateApproved:
		if !now.Before(enr.ExpiresAt) {
			return nil, expiredToken()
		}
		if enr.LastPollAt != nil && now.Sub(*enr.LastPollAt) < PollInterval {
			return &PollOutcome{State: "slow_down"}, nil
		}
		return s.redeem(ctx, enr, now)

	case StateDenied:
		return nil, httpx.Errorf(httpx.CodeDenied, "enrollment denied")
	case StateExpired, StateRedeemed:
		return nil, expiredToken()
	default:
		return nil, fmt.Errorf("pairing: unexpected enrollment state %q", enr.State)
	}
}

// redeem atomically transitions approved -> redeemed (single use) and issues the
// key-bound token pair in the same transaction.
func (s *Service) redeem(ctx context.Context, enr *enrollment, now time.Time) (*PollOutcome, error) {
	trustRoot, err := s.trust.TrustRoot(ctx)
	if err != nil {
		return nil, fmt.Errorf("pairing: trust root: %w", err)
	}
	serverID, err := store.EnsureServer(ctx, s.db, now)
	if err != nil {
		return nil, fmt.Errorf("pairing: server id: %w", err)
	}
	var access, refresh string
	err = store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE enrollments SET state = ?, last_poll_at = ? WHERE id = ? AND state = ?`,
			StateRedeemed, store.FormatTime(now), enr.ID, StateApproved)
		if err != nil {
			return fmt.Errorf("pairing: redeem: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			// A concurrent poll redeemed first: this attempt sees the token as used.
			return expiredToken()
		}
		if enr.DeviceID == "" {
			return fmt.Errorf("pairing: approved enrollment %s has no device", enr.ID)
		}
		access, refresh, err = s.devices.IssueTokens(ctx, tx, enr.DeviceID, enr.JWKThumbprint)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &PollOutcome{
		State:  "approved",
		Device: enr.DeviceID,
		Tokens: &TokenResult{
			DeviceID:     enr.DeviceID,
			AccessToken:  access,
			RefreshToken: refresh,
			TokenType:    "DPoP",
			ExpiresIn:    900,
			TrustRoot:    trustRoot,
			ServerID:     serverID,
		},
	}, nil
}

// invalidPoll is the uniform public error for an unknown device code and for an
// invalid proof or a proof signed by the wrong key (M3-003): identical code and
// message in both cases, so the rendered HTTP body cannot distinguish them.
func invalidPoll() *httpx.Problem {
	return httpx.Errorf(httpx.CodeInvalidArgument, "invalid device code or proof")
}

func expiredToken() *httpx.Problem {
	p := httpx.Errorf(httpx.CodeInvalidArgument, "enrollment expired or already used")
	p.Details = map[string]any{"state": "expired_token"}
	return p
}

// markExpired lazily persists the expired state (best effort).
func (s *Service) markExpired(ctx context.Context, id string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE enrollments SET state = ? WHERE id = ? AND state = ?`,
		StateExpired, id, StatePending)
}

// getEnrollmentByCode fetches an enrollment by its device code hash.
func (s *Service) getEnrollmentByCode(ctx context.Context, codeHash string) (*enrollment, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, device_code_hash, phrase_hash, public_jwk, jwk_thumbprint, label,
		platform, runtime_version, client_ip, state, device_id, created_at, expires_at, decided_at, decided_by, last_poll_at
		FROM enrollments WHERE device_code_hash = ?`, codeHash)
	return scanEnrollment(row)
}

// EnrollmentView is the admin-facing enrollment item (no secrets, no phrase hash).
type EnrollmentView struct {
	ID             string    `json:"id"`
	Label          string    `json:"label"`
	Platform       string    `json:"platform"`
	RuntimeVersion string    `json:"runtimeVersion"`
	Fingerprint    string    `json:"fingerprint"`
	CreatedAt      time.Time `json:"createdAt"`
	ExpiresAt      time.Time `json:"expiresAt"`
	ClientIP       string    `json:"clientIp"`
}

// List returns enrollment views for the given state (default pending); pending
// results exclude already-expired rows.
func (s *Service) List(ctx context.Context, state string) ([]EnrollmentView, error) {
	if state == "" {
		state = StatePending
	}
	switch state {
	case StatePending, StateApproved, StateDenied, StateRedeemed, StateExpired:
	default:
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "unknown state %q", state)
	}
	now := s.now().UTC()
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, label, platform, runtime_version, jwk_thumbprint, created_at, expires_at, client_ip
		   FROM enrollments
		  WHERE state = ? AND (state != ? OR expires_at > ?)
		  ORDER BY created_at, id
		  LIMIT 100`, state, StatePending, store.FormatTime(now))
	if err != nil {
		return nil, fmt.Errorf("pairing: list enrollments: %w", err)
	}
	defer rows.Close()
	var out []EnrollmentView
	for rows.Next() {
		var v EnrollmentView
		var tp string
		var created, expires string
		if err := rows.Scan(&v.ID, &v.Label, &v.Platform, &v.RuntimeVersion, &tp, &created, &expires, &v.ClientIP); err != nil {
			return nil, err
		}
		v.Fingerprint = Fingerprint(tp)
		v.CreatedAt, err = store.ParseTime(created)
		if err != nil {
			return nil, err
		}
		v.ExpiresAt, err = store.ParseTime(expires)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Fingerprint renders the first 16 thumbprint characters grouped in 4s for display.
func Fingerprint(thumbprint string) string {
	s := thumbprint
	if len(s) > 16 {
		s = s[:16]
	}
	var parts []string
	for i := 0; i+4 <= len(s); i += 4 {
		parts = append(parts, s[i:i+4])
	}
	if r := len(s) % 4; r != 0 {
		parts = append(parts, s[len(s)-r:])
	}
	return joinDashes(parts)
}

// Approve transitions a pending enrollment to approved and creates the devices row
// in the same transaction.
func (s *Service) Approve(ctx context.Context, id, decidedBy string) (*EnrollmentView, error) {
	return s.decide(ctx, id, decidedBy, StateApproved)
}

// Deny transitions a pending enrollment to denied.
func (s *Service) Deny(ctx context.Context, id, decidedBy string) (*EnrollmentView, error) {
	return s.decide(ctx, id, decidedBy, StateDenied)
}

func (s *Service) decide(ctx context.Context, id, decidedBy, toState string) (*EnrollmentView, error) {
	now := s.now().UTC()
	err := store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT id, device_code_hash, phrase_hash, public_jwk, jwk_thumbprint, label,
			platform, runtime_version, client_ip, state, device_id, created_at, expires_at, decided_at, decided_by, last_poll_at
			FROM enrollments WHERE id = ?`, id)
		decided, err := scanEnrollment(row)
		if err != nil {
			if err == sql.ErrNoRows {
				return httpx.Errorf(httpx.CodeNotFound, "enrollment not found")
			}
			return err
		}
		if decided.State != StatePending {
			return httpx.Errorf(httpx.CodeConflict, "enrollment is not pending")
		}
		if !now.Before(decided.ExpiresAt) {
			if _, err := tx.ExecContext(ctx,
				`UPDATE enrollments SET state = ? WHERE id = ? AND state = ?`,
				StateExpired, id, StatePending); err != nil {
				return err
			}
			return expiredToken()
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE enrollments SET state = ?, decided_at = ?, decided_by = ? WHERE id = ? AND state = ?`,
			toState, store.FormatTime(now), decidedBy, id, StatePending)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.Errorf(httpx.CodeConflict, "enrollment is not pending")
		}
		if toState == StateApproved {
			deviceID, err := s.devices.CreateFromEnrollment(ctx, tx, decided.Label, decided.Platform,
				decided.PublicJWK, decided.JWKThumbprint, decided.RuntimeVersion)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE enrollments SET device_id = ? WHERE id = ?`, deviceID, id); err != nil {
				return err
			}
			if e := audit.AdminTx(ctx, s.db, s.now, tx, "enrollment.approve", id, audit.OK, map[string]any{
				"deviceId": deviceID, "platform": decided.Platform, "decidedBy": decidedBy,
			}); e != nil {
				return e
			}
			return nil
		}
		// A denial is exactly the "denied grant" the audit requirement names, so it is journalled too
		// (SMUSH_IMPLEMENTATION_SPEC.md:181).
		if e := audit.AdminTx(ctx, s.db, s.now, tx, "enrollment.deny", id, audit.Denied, map[string]any{
			"platform": decided.Platform, "decidedBy": decidedBy,
		}); e != nil {
			return e
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	view, err := s.getViewByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return view, nil
}

// ApprovePhrase approves the single pending unexpired enrollment matching the
// normalized phrase hash (what `smush pair <words>` calls).
func (s *Service) ApprovePhrase(ctx context.Context, phrase, decidedBy string) (*EnrollmentView, error) {
	normalized := NormalizePhrase(phrase)
	hash := PhraseHash(normalized)
	now := s.now().UTC()
	var ids []string
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM enrollments WHERE phrase_hash = ? AND state = ? AND expires_at > ? ORDER BY created_at, id`,
		hash, StatePending, store.FormatTime(now))
	if err != nil {
		return nil, fmt.Errorf("pairing: find by phrase: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(ids) {
	case 0:
		return nil, httpx.Errorf(httpx.CodeNotFound, "no pending enrollment matches this phrase")
	case 1:
		return s.Approve(ctx, ids[0], decidedBy)
	default:
		return nil, httpx.Errorf(httpx.CodeConflict, "multiple pending enrollments match this phrase")
	}
}

// getViewByID returns the admin view for one enrollment.
func (s *Service) getViewByID(ctx context.Context, id string) (*EnrollmentView, error) {
	var v EnrollmentView
	var tp string
	var created, expires string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, label, platform, runtime_version, jwk_thumbprint, created_at, expires_at, client_ip
		   FROM enrollments WHERE id = ?`, id,
	).Scan(&v.ID, &v.Label, &v.Platform, &v.RuntimeVersion, &tp, &created, &expires, &v.ClientIP)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, httpx.Errorf(httpx.CodeNotFound, "enrollment not found")
		}
		return nil, err
	}
	v.Fingerprint = Fingerprint(tp)
	v.CreatedAt, err = store.ParseTime(created)
	if err != nil {
		return nil, err
	}
	v.ExpiresAt, err = store.ParseTime(expires)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// scanEnrollment reads one enrollment row; returns sql.ErrNoRows when absent.
func scanEnrollment(row *sql.Row) (*enrollment, error) {
	var e enrollment
	var created, expires string
	var decidedAt *string
	var lastPollAt *string
	var deviceID *string
	var clientIP *string
	if err := row.Scan(&e.ID, &e.DeviceCodeHash, &e.PhraseHash, &e.PublicJWK, &e.JWKThumbprint, &e.Label,
		&e.Platform, &e.RuntimeVersion, &clientIP, &e.State, &deviceID, &created, &expires, &decidedAt,
		&e.DecidedBy, &lastPollAt); err != nil {
		return nil, err
	}
	if clientIP != nil {
		e.ClientIP = *clientIP
	}
	if deviceID != nil {
		e.DeviceID = *deviceID
	}
	if decidedAt != nil {
		t, err := store.ParseTime(*decidedAt)
		if err != nil {
			return nil, err
		}
		e.DecidedAt = t
	}
	if lastPollAt != nil {
		t, err := store.ParseTime(*lastPollAt)
		if err != nil {
			return nil, err
		}
		e.LastPollAt = &t
	}
	var err error
	if e.CreatedAt, err = store.ParseTime(created); err != nil {
		return nil, err
	}
	if e.ExpiresAt, err = store.ParseTime(expires); err != nil {
		return nil, err
	}
	return &e, nil
}

func sha256hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func joinDashes(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "-"
		}
		out += p
	}
	return out
}
