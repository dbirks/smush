package audit

import (
	"context"
	"database/sql"
	"time"
)

// Admin appends one administrative-change event (SMUSH_IMPLEMENTATION_SPEC.md §"Audit
// administrative changes"). It is the one-line form every control-plane handler uses so the
// trail reads alike:
//
//   - ActorKind/ActorID (and RequestID) come from ctx, i.e. from the admin identity the api
//     middleware attached — callers never pass a self-declared actor.
//   - action is "<noun>.<verb>" ("app.create", "token.revoke", "admin.login").
//   - target is the id of the row the change touched (app id, token id, secret name, ...).
//   - outcome is "", OK, Denied or Error; "" means OK, which is what a change that succeeded
//     records. A denied action records Denied; a failed attempt records Error.
//   - ectx carries metadata only. Never put a secret, token, password or request payload in it:
//     Record redacts credential-shaped keys and values (Redact) as a backstop, but the writers
//     must not rely on redaction to keep plaintext out of the append-only trail.
//
// A failed audit write is returned to the caller and fails the request: the writers of this
// shape (internal/permissions, internal/releases/deploy.go, internal/appconfig) all treat an
// audit record as part of the change, so an administrative change that cannot be journalled
// does not happen. Where the event describes a change that is already durable, the caller logs
// instead (see internal/snapshots auditEvent).
func Admin(ctx context.Context, db *sql.DB, now func() time.Time, action, target, outcome string, ectx map[string]any) error {
	return New(db, now).Record(ctx, Event{Action: action, Target: target, Outcome: outcome, Context: ectx})
}

// AdminTx is Admin inside the caller's transaction, so the event and the change commit or roll
// back together. tx may be nil, which is Record.
func AdminTx(ctx context.Context, db *sql.DB, now func() time.Time, tx *sql.Tx, action, target, outcome string, ectx map[string]any) error {
	return New(db, now).RecordTx(ctx, tx, Event{Action: action, Target: target, Outcome: outcome, Context: ectx})
}
