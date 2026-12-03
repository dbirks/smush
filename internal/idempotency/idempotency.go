// Package idempotency stores responses to replayed outbox requests.
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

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
	hash := sha256.Sum256(body)
	digest := hex.EncodeToString(hash[:])
	actor := httpx.ActorFrom(r.Context())
	// The lock's identity includes the database, actor, concrete route, and key.
	lockID := lockKey{db, string(actor.Kind), actor.ID, route, key}
	release := acquire(lockID)
	defer release()
	var storedHash string
	var status int
	var response []byte
	var created int64
	err = db.QueryRowContext(r.Context(), `SELECT body_sha256,status,response,created_at FROM idempotency_receipts WHERE actor_kind=? AND actor_id=? AND route=? AND key=?`, actor.Kind, actor.ID, route, key).Scan(&storedHash, &status, &response, &created)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && now().UnixNano()-created < int64(24*time.Hour) {
		if storedHash != digest {
			return httpx.Errorf(httpx.CodeConflict, "Idempotency-Key already used with a different body")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, err = w.Write(response)
		return err
	}
	rec := httptest.NewRecorder()
	if err = handler(rec, r); err != nil {
		return err
	}
	result := rec.Result()
	defer result.Body.Close()
	_, err = db.ExecContext(r.Context(), `INSERT INTO idempotency_receipts(actor_kind,actor_id,route,key,body_sha256,status,response,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(actor_kind,actor_id,route,key) DO UPDATE SET body_sha256=excluded.body_sha256,status=excluded.status,response=excluded.response,created_at=excluded.created_at`, actor.Kind, actor.ID, route, key, digest, result.StatusCode, rec.Body.Bytes(), now().UnixNano())
	if err != nil {
		return err
	}
	for k, values := range result.Header {
		for _, v := range values {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(result.StatusCode)
	_, err = w.Write(rec.Body.Bytes())
	return err
}
