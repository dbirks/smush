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
//     middleware attached — callers never pass a self-declared actor. Where the identity only
//     becomes known by performing the change (a console login is what authenticates the
//     caller), use AdminActor with the server-resolved id instead.
//   - action is "<noun>.<verb>" ("app.create", "token.revoke", "admin.login").
//   - target is the id of the row the change touched (app id, token id, secret name, ...).
//     It is checked against the credential *value* rules (Event docs, RR40-005).
//   - outcome is "", OK, Denied or Error; "" means OK, which is what a change that succeeded
//     records. A denied action records Denied; a failed attempt records Error.
//   - ectx carries metadata only. Never put a secret, token, password or request payload in it:
//     Record redacts credential-shaped keys and values (Redact) as a backstop, but the writers
//     must not rely on redaction to keep plaintext out of the append-only trail.
//
// A failed audit write is returned to the caller and fails the request: the writers of this
// shape (internal/permissions, internal/releases/deploy.go, internal/appconfig) all treat an
// audit record as part of the change, so an administrative change that cannot be journalled
// does not happen.
//
// The ctx is detached from cancellation and deadlines with context.WithoutCancel before the
// write (RR40-003), keeping its values — the actor and the request id still come from it. A
// client disconnect between the change and its journal write therefore cannot drop the event;
// what it can no longer do is receive the answer, which the caller has already computed.
//
// Residual, stated rather than claimed away (RR40-003, RR40-006):
//
//   - Only AdminTx is atomic with the change it describes. Admin and AdminActor journal after
//     the fact, so when the INSERT fails the caller fails the request with the change already
//     durable; the operator sees an error whose effect is real, and a retry journals a second
//     row for one change or leaves the first with none. Wrap the state write and the event in
//     one store.Tx + AdminTx wherever the change can be rolled back.
//   - Redact is best-effort by design (spec §O-01). It now catches a value formatted as a
//     password hash in PHC form (argon2/scrypt/bcrypt) and a key named hash, phc, verifier or
//     credential, but a secret that is neither credential-shaped nor under a secret-named key —
//     a short password under "note", a ≥32-character single-case run kept by the blob rule's
//     word exemption — is still stored verbatim. The guarantee is the writer's, not the
//     redactor's.
//   - Where the event describes a change that must survive the journal being unavailable (a
//     snapshot the operator asked for), the caller logs instead of failing: see
//     internal/snapshots auditEvent.
func Admin(ctx context.Context, db *sql.DB, now func() time.Time, action, target, outcome string, ectx map[string]any) error {
	return AdminActor(ctx, db, now, "", "", action, target, outcome, ectx)
}

// AdminActor is Admin with an explicit actor override: a non-empty kind/id wins over the ones in
// ctx, empty falls back to ctx as usual. Use it only for a server-derived identity that did not
// exist when the request was authenticated — a successful console login, whose actor is the
// administrator Login just resolved. A caller never takes an actor from request content.
func AdminActor(ctx context.Context, db *sql.DB, now func() time.Time, actorKind, actorID, action, target, outcome string, ectx map[string]any) error {
	return New(db, now).Record(context.WithoutCancel(ctx), Event{
		ActorKind: actorKind, ActorID: actorID,
		Action: action, Target: target, Outcome: outcome, Context: ectx,
	})
}

// AdminTx is Admin inside the caller's transaction, so the event and the change commit or roll
// back together. tx may be nil, which is Record — i.e. no atomicity at all (RR40-004): pass the
// real tx or call Admin.
func AdminTx(ctx context.Context, db *sql.DB, now func() time.Time, tx *sql.Tx, action, target, outcome string, ectx map[string]any) error {
	return New(db, now).RecordTx(context.WithoutCancel(ctx), tx, Event{
		Action: action, Target: target, Outcome: outcome, Context: ectx,
	})
}
