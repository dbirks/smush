// Package idempotency stores the responses of outbox requests so replays can
// return them without re-dispatching.
//
// Crash safety (M5-001): before the upstream call, the request is reserved
// under its Idempotency-Key in a committed transaction (state 'in_progress',
// with the actor, concrete route and body hash). The outcome of the call —
// including the rendered error of a failed handler, which may have completed
// the upstream effect — is then settled on the same row (state 'done') and
// replayed verbatim within the 24-hour window. A replay that finds the key
// still 'in_progress' has an unknown previous outcome: the attempt is in
// flight in another process, or it crashed after the upstream call. It must
// never call upstream again, so it is answered with 409 CONFLICT
// (non-retryable) "previous attempt outcome unknown" and the client retries
// only with a fresh key.
//
// Retention: receipts are not kept forever. Prune (prune.go) deletes settled
// rows past the replay window and in_progress rows whose attempt was abandoned;
// the server calls it from its periodic cleanup ticker.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Receipt states (idempotency_receipts.state, migration 005).
const (
	stateInProgress = "in_progress"
	stateDone       = "done"
)

// replayWindow is how long a settled response is replayed verbatim.
const replayWindow = 24 * time.Hour

// Locks coordinate concurrent requests in this process, including separate route instances.
var locks = struct {
	sync.Mutex
	entries map[lockKey]*entry
}{entries: make(map[lockKey]*entry)}

type lockKey struct {
	db                    *sql.DB
	actor, id, route, key string
}
type entry struct {
	sync.Mutex
	refs int
}

func acquire(key lockKey) func() {
	locks.Lock()
	e := locks.entries[key]
	if e == nil {
		e = &entry{}
		locks.entries[key] = e
	}
	e.refs++
	locks.Unlock()
	e.Lock()
	return func() {
		e.Unlock()
		locks.Lock()
		e.refs--
		if e.refs == 0 {
			delete(locks.entries, key)
		}
		locks.Unlock()
	}
}

// receipt is one idempotency_receipts row.
type receipt struct {
	state    string
	bodyHash string
	status   int
	response []byte
	created  int64
}

func lookupReceipt(ctx context.Context, db *sql.DB, actor *httpx.Actor, route, key string) (*receipt, bool, error) {
	var r receipt
	err := db.QueryRowContext(ctx,
		`SELECT state, body_sha256, status, response, created_at FROM idempotency_receipts
		   WHERE actor_kind=? AND actor_id=? AND route=? AND key=?`,
		actor.Kind, actor.ID, route, key).Scan(&r.state, &r.bodyHash, &r.status, &r.response, &r.created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &r, true, nil
}

// unknownOutcome is the non-retryable conflict returned when a replay finds a
// key whose previous attempt has no stored response.
func unknownOutcome() error {
	return httpx.Errorf(httpx.CodeConflict, "previous attempt outcome unknown")
}

func isUniqueViolation(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique constraint failed") || strings.Contains(s, "constraint failed: unique")
}

func bodyConflict() error {
	return httpx.Errorf(httpx.CodeConflict, "Idempotency-Key already used with a different body")
}

// writeStored replays a settled response verbatim.
func writeStored(w http.ResponseWriter, r *receipt) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(r.status)
	_, err := w.Write(r.response)
	return err
}

// writeRecorded copies the handler's recorded response to the client.
func writeRecorded(w http.ResponseWriter, rec *httptest.ResponseRecorder) error {
	for k, values := range rec.Header() {
		for _, v := range values {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(rec.Code)
	_, err := w.Write(rec.Body.Bytes())
	return err
}

// beforeReserve is a test hook invoked after the initial receipt lookup.
var beforeReserve func(*sql.DB)

type reservationResult int

const (
	reservationRefused reservationResult = iota
	reservationAcquired
	reservationReplayed
)

// reserve atomically takes the key for a new attempt. An expired settled row
// is flipped to in_progress with a conditional update so that only one of
// several racing processes (separate connections, a restart) can win; the
// losers re-read the row and either refuse with unknownOutcome or replay the
// winner's settled response.
func reserve(ctx context.Context, db *sql.DB, now func() time.Time, w http.ResponseWriter, actor *httpx.Actor, route, key, digest string) (reservationResult, error) {
	for {
		at := now().UnixNano()
		cutoff := at - int64(replayWindow)
		res, err := db.ExecContext(ctx,
			`UPDATE idempotency_receipts
			   SET state = ?, body_sha256 = ?, started_at = ?, created_at = ?, status = 0, response = x''
			 WHERE actor_kind = ? AND actor_id = ? AND route = ? AND key = ?
			   AND state = 'done' AND created_at <= ?`,
			stateInProgress, digest, at, at, actor.Kind, actor.ID, route, key, cutoff)
		if err != nil {
			return reservationRefused, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return reservationRefused, err
		}
		if n == 1 {
			return reservationAcquired, nil
		}
		_, err = db.ExecContext(ctx,
			`INSERT INTO idempotency_receipts (actor_kind, actor_id, route, key, body_sha256, status, response, created_at, state, started_at)
			   VALUES (?, ?, ?, ?, ?, 0, x'', ?, ?, ?)`,
			actor.Kind, actor.ID, route, key, digest, at, stateInProgress, at)
		if err == nil {
			return reservationAcquired, nil
		}
		if !isUniqueViolation(err) {
			return reservationRefused, err
		}
		// Lost an insert race: classify against the winner's row.
		stored, found, lerr := lookupReceipt(ctx, db, actor, route, key)
		if lerr != nil {
			return reservationRefused, lerr
		}
		switch {
		case !found:
			// The row vanished between statements (no such path today); retry.
		case stored.state == stateInProgress:
			return reservationRefused, unknownOutcome()
		case now().UnixNano()-stored.created < int64(replayWindow) && stored.bodyHash == digest:
			return reservationReplayed, writeStored(w, stored)
		case now().UnixNano()-stored.created < int64(replayWindow):
			return reservationRefused, bodyConflict()
		default:
			// Settled but expired: loop; the conditional update flips it.
		}
	}
}

// Execute checks and stores a response after the route has authorized its actor.
func Execute(db *sql.DB, now func() time.Time, w http.ResponseWriter, r *http.Request, route string, handler httpx.HandlerFunc) error {
	key := r.Header.Get("Idempotency-Key")
	if key == "" && httpx.ActorFrom(r.Context()).Kind != httpx.ActorDevice {
		// Admin/console/CLI calls are interactive and not replayed from an outbox: the key is optional.
		return handler(w, r)
	}
	if key == "" || len(key) > 255 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "Idempotency-Key is required for device calls and must be at most 255 bytes")
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "cannot read request body")
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	actor := httpx.ActorFrom(r.Context())
	ctx := r.Context()

	// The lock's identity includes the database, actor, concrete route, and key.
	lockID := lockKey{db, string(actor.Kind), actor.ID, route, key}
	release := acquire(lockID)
	defer release()

	// 1. Fast path: a known receipt answers without touching the dispatch path.
	stored, found, err := lookupReceipt(ctx, db, actor, route, key)
	if err != nil {
		return err
	}
	if found {
		switch stored.state {
		case stateInProgress:
			// The previous attempt for this key was dispatched but never
			// settled: it is in flight elsewhere, or it crashed after the
			// upstream call. Replaying would repeat the effect.
			return unknownOutcome()
		case stateDone:
			if now().UnixNano()-stored.created < int64(replayWindow) {
				if stored.bodyHash != digest {
					return bodyConflict()
				}
				return writeStored(w, stored)
			}
		}
		// No receipt, or one older than the window: reserve a new attempt.
	}
	if beforeReserve != nil {
		beforeReserve(db)
	}
	result, err := reserve(ctx, db, now, w, actor, route, key, digest)
	if err != nil || result != reservationAcquired {
		return err
	}

	// 2. Dispatch: the reservation is already committed, so a crash from here
	//    on leaves an in_progress row that replays refuse (M5-001).
	rec := httptest.NewRecorder()
	hErr := handler(rec, r)

	// 3. Settle the outcome whether the handler succeeded or failed: a failed
	//    handler may have completed the upstream effect, and only the stored
	//    response tells a replay that it already happened.
	settle := rec
	if hErr != nil {
		settle = httptest.NewRecorder()
		// Render exactly what the API layer writes for this error, so the
		// stored response matches the live one byte for byte.
		httpx.WriteError(settle, r, hErr)
	}
	res, err := db.ExecContext(ctx,
		`UPDATE idempotency_receipts SET state=?, status=?, response=?, created_at=?
		  WHERE actor_kind=? AND actor_id=? AND route=? AND key=?`,
		stateDone, settle.Code, settle.Body.Bytes(), now().UnixNano(),
		actor.Kind, actor.ID, route, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		// The row vanished under us (no such path today): never deliver a
		// success we cannot prove a replay will return.
		return unknownOutcome()
	}
	if hErr != nil {
		// The API layer renders the same problem to the client; the bytes
		// stored above are what a replay will return.
		return hErr
	}
	return writeRecorded(w, rec)
}
