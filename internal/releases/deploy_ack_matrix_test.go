package releases

// Tests for the untested device-ack cases listed in
// docs/research/server-ack-replay.md: the whole checkTransition matrix (B-04),
// an unknown sequence for the owning device (D), the terminal rolled_back state
// (F), the STALE_REVISION / NOT_FOUND codes (B, D) and the healthy-generation
// rules (E1/E2). Everything runs through Deployer.Ack, plus the mounted
// POST /device/ack handler where the research notes say the HTTP status itself is
// unpinned. No production code is changed by this file.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// ackDeviceStatuses are the statuses a device may report on /device/ack. 'queued'
// is server-owned and is exercised separately (validateAck rejects it with 400,
// never 409).
var ackDeviceStatuses = []string{DeployDownloading, DeployActivating, DeployBlocked,
	DeployHealthy, DeployFailed, DeployRolledBack}

// ackStoredStatuses are every status a deployments row can hold.
var ackStoredStatuses = slices.Concat([]string{DeployQueued}, ackDeviceStatuses)

// ackTransitionRules spells out the B-04 machine of checkTransition as data, so
// the matrix test states the expectation independently of the switch it checks.
var ackTransitionRules = map[string][]string{
	DeployQueued:      {DeployDownloading, DeployBlocked, DeployFailed},
	DeployDownloading: {DeployActivating, DeployBlocked, DeployFailed},
	DeployActivating:  {DeployHealthy, DeployFailed, DeployBlocked},
	DeployBlocked:     {DeployDownloading, DeployFailed, DeployRolledBack},
	DeployHealthy:     {DeployRolledBack},
	DeployFailed:      {DeployRolledBack},
	DeployRolledBack:  nil, // terminal: only the identical ack is accepted again
}

// ackWantConflict reports whether checkTransition must reject from → to.
func ackWantConflict(from, to string) bool {
	if from == to {
		return false // idempotent repeat
	}
	return !slices.Contains(ackTransitionRules[from], to)
}

// newAckStack is a deployStack with one app and one generation staged to devWatch.
func newAckStack(t *testing.T, appKey string) (*deployStack, string, int64) {
	t.Helper()
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, appKey)
	g := s.generation(app, []string{"watchos"}, "ack matrix bundle")
	return s, app, g.Generation
}

// walkTo stages a fresh queued deployment and drives it with legal acks to want,
// returning that deployment.
func (s *deployStack) walkTo(t *testing.T, app string, gen int64, want string) *Deployment {
	t.Helper()
	dep, err := s.dep.Deploy(s.ctx, devWatch, app, gen, "admin", false)
	if err != nil {
		t.Fatalf("deploy for walk to %s: %v", want, err)
	}
	if dep.Status != DeployQueued {
		t.Fatalf("fresh deployment status = %s, want queued", dep.Status)
	}
	step := func(status string, observed *int64, detail string) {
		t.Helper()
		if err := s.ack(devWatch, app, dep, status, observed, detail); err != nil {
			t.Fatalf("walk %s → %s: %v", dep.Status, status, err)
		}
	}
	switch want {
	case DeployQueued:
	case DeployDownloading:
		step(DeployDownloading, nil, "walk: downloading")
	case DeployActivating:
		step(DeployDownloading, nil, "walk: downloading")
		step(DeployActivating, nil, "walk: activating")
	case DeployBlocked:
		step(DeployDownloading, nil, "walk: downloading")
		step(DeployBlocked, nil, "walk: blocked on a fake precondition")
	case DeployHealthy:
		step(DeployDownloading, nil, "walk: downloading")
		step(DeployActivating, nil, "walk: activating")
		step(DeployHealthy, &gen, "walk: healthy")
	case DeployFailed:
		step(DeployDownloading, nil, "walk: downloading")
		step(DeployFailed, nil, "walk: failed for a synthetic reason")
	case DeployRolledBack:
		step(DeployDownloading, nil, "walk: downloading")
		step(DeployActivating, nil, "walk: activating")
		step(DeployHealthy, &gen, "walk: healthy")
		step(DeployRolledBack, &gen, "walk: synthetic local fallback")
	default:
		t.Fatalf("walkTo: cannot reach %q", want)
	}
	cur, err := s.dep.GetBySequence(s.ctx, devWatch, app, dep.Sequence)
	if err != nil {
		t.Fatalf("read walked deployment: %v", err)
	}
	if cur.Status != want {
		t.Fatalf("walk to %s landed on %s", want, cur.Status)
	}
	return cur
}

// TestAckTransitionMatrixCoversEveryPair drives every stored status against every
// device-reportable status through the real Ack path and asserts the outcome of
// each of the 7×6 pairs against the B-04 table (from == to is the idempotent
// repeat). A fresh sequence is used per pair, because a legal ack moves the row.
func TestAckTransitionMatrixCoversEveryPair(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.matrix")
	// A healthy ack must report the staged generation, so every pair heading for a
	// healthy state passes this one; it must not change the transition verdict.
	observed := gen

	for _, from := range ackStoredStatuses {
		for _, to := range ackDeviceStatuses {
			name := fmt.Sprintf("%s_to_%s", from, to)
			t.Run(name, func(t *testing.T) {
				cur := s.walkTo(t, app, gen, from)
				var got *Deployment
				var err error
				switch {
				case to == DeployHealthy:
					got, err = s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: cur.Sequence,
						Status: to, ObservedGeneration: &observed, Detail: "matrix ack"})
				case to == DeployRolledBack:
					got, err = s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: cur.Sequence,
						Status: to, Detail: "matrix ack: synthetic fallback"})
				default:
					got, err = s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: cur.Sequence,
						Status: to, Detail: "matrix ack"})
				}
				if ackWantConflict(from, to) {
					mustCode(t, err, httpx.CodeConflict)
					if !strings.Contains(err.Error(), from) || !strings.Contains(err.Error(), to) {
						t.Errorf("conflict message must name both ends: %v", err)
					}
					// A rejected transition records nothing (research notes, case C).
					after, aerr := s.dep.GetBySequence(s.ctx, devWatch, app, cur.Sequence)
					if aerr != nil {
						t.Fatalf("reread: %v", aerr)
					}
					if after.Status != from || after.Detail != cur.Detail {
						t.Errorf("rejected %s → %s changed the row: %+v", from, to, after)
					}
					return
				}
				if err != nil {
					t.Fatalf("legal %s → %s rejected: %v", from, to, err)
				}
				if got.Status != to {
					t.Errorf("after %s → %s status = %s", from, to, got.Status)
				}
				if to == DeployRolledBack {
					// G-02: the explanation is what was reported.
					if !strings.HasPrefix(got.Detail, "matrix ack") {
						t.Errorf("rolled_back detail = %q", got.Detail)
					}
					// Terminal: nothing advances from here (case F).
					mustCode(t, s.ackSeq(devWatch, app, cur.Sequence, DeployDownloading, nil, "nope"),
						httpx.CodeConflict)
				}
			})
		}
	}

	// 'queued' is server-owned: the schema/validateAck layer answers 400 before the
	// transition machine is consulted, from every state.
	for _, from := range ackStoredStatuses {
		cur := s.walkTo(t, app, gen, from)
		err := s.ackSeq(devWatch, app, cur.Sequence, DeployQueued, nil, "device claims queued")
		mustCode(t, err, httpx.CodeInvalidArgument)
	}
}

// TestCheckTransitionAgreesWithTheMatrix is the cheap pure-function twin of the
// matrix test: it calls checkTransition directly for all 49 pairs, including
// 'queued' as the reported status (which Ack rejects earlier, at validateAck), and
// pins the 500 INTERNAL for a stored status the machine does not know.
func TestCheckTransitionAgreesWithTheMatrix(t *testing.T) {
	for _, from := range ackStoredStatuses {
		for _, to := range slices.Concat(ackDeviceStatuses, []string{DeployQueued}) {
			err := checkTransition(from, Ack{Status: to})
			if ackWantConflict(from, to) {
				mustCode(t, err, httpx.CodeConflict)
				continue
			}
			if err != nil {
				t.Errorf("checkTransition(%s, %s) = %v, want nil", from, to, err)
			}
		}
	}
	err := checkTransition("exploded", Ack{Status: DeployHealthy})
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "exploded") {
		t.Errorf("unknown stored status message: %v", err)
	}
}

// TestAckUnknownSequenceIsNotFound is case D: a sequence that was never deployed
// to this device/app answers 404 NOT_FOUND, exactly like a sequence belonging to
// another device, so the endpoint cannot probe other devices. Checked at the unit
// level and over HTTP.
func TestAckUnknownSequenceIsNotFound(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.noseq")
	live := s.walkTo(t, app, gen, DeployDownloading)

	for _, seq := range []int64{live.Sequence + 1, live.Sequence + 77, 99, 1 << 40} {
		_, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: seq, Status: DeployDownloading})
		mustCode(t, err, httpx.CodeNotFound)
		if !strings.Contains(err.Error(), "no deployment sequence") {
			t.Errorf("unknown sequence %d message = %v", seq, err)
		}
	}
	// A device with no deployments at all gets the same answer.
	mustCode(t, s.ackSeq(devSecond, app, live.Sequence, DeployDownloading, nil, ""), httpx.CodeNotFound)

	// Nothing was created or changed by the probing.
	all, err := s.dep.History(s.ctx, app, devWatch, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Sequence != live.Sequence || all[0].Status != DeployDownloading {
		t.Errorf("unknown-sequence acks changed history: %+v", all)
	}
	if live.ObservedGeneration != nil {
		t.Errorf("unexpected observation on the live row: %+v", live)
	}

	// Same answer on the wire: 404 with the NOT_FOUND problem code.
	httpAck := newHTTPAck(t, s, devWatch)
	code, body := httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`, app, live.Sequence+5))
	if code != http.StatusNotFound || !strings.Contains(body, httpx.CodeNotFound) {
		t.Errorf("unknown sequence over HTTP: %d %s", code, body)
	}
}

// TestAckUnknownAppIsNotFound pins the other NOT_FOUND: a well-formed UUID that is
// not an app, resolved before any deployment table read.
func TestAckUnknownAppIsNotFound(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.noapp")
	s.walkTo(t, app, gen, DeployDownloading)
	const unknownApp = "0a1b2c3d-0e0f-4114-8114-0d1e2f304152"

	_, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: unknownApp, Sequence: 1, Status: DeployDownloading})
	mustCode(t, err, httpx.CodeNotFound)
	if !strings.Contains(err.Error(), "unknown app") {
		t.Errorf("unknown app message = %v", err)
	}
	httpAck := newHTTPAck(t, s, devWatch)
	code, body := httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":1,"status":"downloading"}`, unknownApp))
	if code != http.StatusNotFound || !strings.Contains(body, httpx.CodeNotFound) {
		t.Errorf("unknown app over HTTP: %d %s", code, body)
	}
	// The order in the notes: a malformed ack is judged before the app lookup, so
	// it never leaks whether an app exists.
	code, body = httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":0,"status":"downloading"}`, unknownApp))
	if code != http.StatusBadRequest || !strings.Contains(body, httpx.CodeInvalidArgument) {
		t.Errorf("bad ack for unknown app: %d %s, want 400 INVALID_ARGUMENT", code, body)
	}
}

// TestAckAfterRolledBackRejectsEveryAdvance is case F: rolled_back is terminal for
// its sequence, so every non-identical ack is 409 CONFLICT and records nothing.
func TestAckAfterRolledBackRejectsEveryAdvance(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.terminal")
	rb := s.walkTo(t, app, gen, DeployRolledBack)
	before := rb.Detail

	for _, to := range []string{DeployDownloading, DeployActivating, DeployBlocked,
		DeployHealthy, DeployFailed} {
		t.Run("rolled_back_to_"+to, func(t *testing.T) {
			var observed *int64
			if to == DeployHealthy {
				observed = &gen // must not rescue an illegal transition
			}
			_, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: rb.Sequence,
				Status: to, ObservedGeneration: observed, Detail: "trying to revive a terminal row"})
			mustCode(t, err, httpx.CodeConflict)
			if !strings.Contains(err.Error(), DeployRolledBack) {
				t.Errorf("conflict should name the terminal state: %v", err)
			}
			after, aerr := s.dep.GetBySequence(s.ctx, devWatch, app, rb.Sequence)
			if aerr != nil {
				t.Fatal(aerr)
			}
			if after.Status != DeployRolledBack || after.Detail != before {
				t.Errorf("rejected ack mutated the terminal row: %+v", after)
			}
		})
	}

	// A stale rolled_back sequence stays STALE_REVISION, not CONFLICT: staleness is
	// judged first (case B before case C).
	_, err := s.dep.Deploy(s.ctx, devWatch, app, gen, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, s.ackSeq(devWatch, app, rb.Sequence, DeployFailed, nil, "late report"),
		httpx.CodeStaleRevision)
}

// TestAckRolledBackRepeatIsIdempotent is the repeated-rolled_back half of case F
// and case A: the same status again is accepted, refreshes detail, keeps the
// recorded observation and stays terminal.
func TestAckRolledBackRepeatIsIdempotent(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.rbrepeat")
	rb := s.walkTo(t, app, gen, DeployRolledBack)
	if rb.ObservedGeneration == nil || *rb.ObservedGeneration != gen {
		t.Fatalf("walk lost the observation: %+v", rb)
	}

	// The repeat omits observedGeneration: the stored observation must survive.
	got, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: rb.Sequence,
		Status: DeployRolledBack, Detail: "still running last known good"})
	if err != nil {
		t.Fatalf("repeated rolled_back ack: %v", err)
	}
	if got.Status != DeployRolledBack {
		t.Errorf("status = %s, want rolled_back", got.Status)
	}
	if got.Detail != "still running last known good" {
		t.Errorf("detail = %q, want the refreshed text", got.Detail)
	}
	if got.ObservedGeneration == nil || *got.ObservedGeneration != gen {
		t.Errorf("repeated ack lost the observation: %+v", got)
	}
	if got.Sequence != rb.Sequence {
		t.Errorf("sequence moved: %d after %d", got.Sequence, rb.Sequence)
	}

	// Over HTTP the repeat is a plain 200 carrying the canonical app UUID.
	httpAck := newHTTPAck(t, s, devWatch)
	code, body := httpAck(fmt.Sprintf(
		`{"appUuid":"%s","sequence":%d,"status":"rolled_back","detail":"third report"}`, app, rb.Sequence))
	if code != http.StatusOK {
		t.Fatalf("repeated rolled_back over HTTP: %d %s", code, body)
	}
	if !strings.Contains(body, `"status":"rolled_back"`) || !strings.Contains(body, `"appId":"`+app+`"`) {
		t.Errorf("unexpected ack response body: %s", body)
	}
	final, err := s.dep.GetBySequence(s.ctx, devWatch, app, rb.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != DeployRolledBack || final.Detail != "third report" {
		t.Errorf("final row = %+v", final)
	}

	// G-02: the idempotent repeat is not an escape hatch for a silent fallback.
	mustCode(t, s.ackSeq(devWatch, app, rb.Sequence, DeployRolledBack, nil, "   "),
		httpx.CodeInvalidArgument)
}

// TestAckStaleSequenceCheckedBeforeTransition is case B (and the B/C ordering): a
// superseded sequence answers 409 STALE_REVISION whether or not its transition
// would have been legal, records the late report as detail on its own row, and
// leaves the live deployment alone.
func TestAckStaleSequenceCheckedBeforeTransition(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.ack.stale")
	s.generation(app, []string{"watchos"}, "stale one")
	s.generation(app, []string{"watchos"}, "stale two")

	first, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.dep.Deploy(s.ctx, devWatch, app, 2, "admin", false)
	if err != nil {
		t.Fatal(err)
	}

	// Legal transition (queued → downloading) but stale: STALE_REVISION, never
	// CONFLICT.
	_, err = s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: first.Sequence, Status: DeployDownloading})
	mustCode(t, err, httpx.CodeStaleRevision)
	if !strings.Contains(err.Error(), "current is 2") {
		t.Errorf("stale ack must say what is current: %v", err)
	}
	// Illegal transition on a stale sequence is still stale, not a conflict.
	_, err = s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: first.Sequence,
		Status: DeployHealthy, ObservedGeneration: int64Ptr(1)})
	mustCode(t, err, httpx.CodeStaleRevision)
	if problemCode(err) == httpx.CodeConflict {
		t.Error("stale check must win over the transition machine")
	}

	// The live row is untouched by both.
	live, err := s.dep.Status(s.ctx, devWatch, app)
	if err != nil {
		t.Fatal(err)
	}
	if live.Sequence != second.Sequence || live.Status != DeployQueued || live.ObservedGeneration != nil {
		t.Errorf("stale acks moved the live deployment: %+v", live)
	}
	// The superseded row kept its status and recorded the late reports.
	old, err := s.dep.GetBySequence(s.ctx, devWatch, app, first.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != DeployQueued {
		t.Errorf("stale row status = %s, want queued", old.Status)
	}
	if !strings.Contains(old.Detail, "stale ack healthy at sequence 1") ||
		!strings.Contains(old.Detail, "current sequence 2") {
		t.Errorf("stale note not recorded: %+v", old)
	}

	// On the wire the code is 409 + STALE_REVISION.
	httpAck := newHTTPAck(t, s, devWatch)
	code, body := httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`,
		app, first.Sequence))
	if code != http.StatusConflict || !strings.Contains(body, httpx.CodeStaleRevision) {
		t.Errorf("stale ack over HTTP: %d %s, want 409 STALE_REVISION", code, body)
	}
	if strings.Contains(body, httpx.CodeConflict) {
		t.Errorf("stale ack relabelled as CONFLICT: %s", body)
	}
	// The same ack against the live sequence is accepted, proving the row was only
	// superseded, not poisoned.
	code, body = httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`,
		app, second.Sequence))
	if code != http.StatusOK {
		t.Errorf("live-sequence ack: %d %s", code, body)
	}
}

// TestAckHealthyGenerationRules is case E: 'healthy' must carry observedGeneration
// and it must match the staged generation, or the row stays activating. Checked at
// the unit level (code + field) and on the wire (400 / 422).
func TestAckHealthyGenerationRules(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.generation")
	dep := s.walkTo(t, app, gen, DeployActivating)

	// E1: missing observedGeneration → 400 INVALID_ARGUMENT on that field.
	err := s.ackSeq(devWatch, app, dep.Sequence, DeployHealthy, nil, "feels fine")
	mustCode(t, err, httpx.CodeInvalidArgument)
	mustField(t, err, "observedGeneration")

	// E2: a wrong generation → 422 INCOMPATIBLE.
	wrong := gen + 6
	_, err = s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: dep.Sequence,
		Status: DeployHealthy, ObservedGeneration: &wrong})
	mustCode(t, err, httpx.CodeIncompatible)
	if !strings.Contains(err.Error(), fmt.Sprintf("generation %d", gen)) {
		t.Errorf("incompatible message must name the staged generation: %v", err)
	}
	for _, bad := range []int64{gen + 1, gen + 3, 1 << 40} {
		if _, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: dep.Sequence,
			Status: DeployHealthy, ObservedGeneration: &bad}); problemCode(err) != httpx.CodeIncompatible {
			t.Errorf("healthy on generation %d: %v, want INCOMPATIBLE", bad, err)
		}
	}

	// The server still refuses to call the deployment healthy.
	live, err := s.dep.Status(s.ctx, devWatch, app)
	if err != nil {
		t.Fatal(err)
	}
	if live.Status != DeployActivating {
		t.Errorf("status after rejected healthy acks = %s, want activating", live.Status)
	}
	if live.ObservedGeneration != nil {
		t.Errorf("a rejected healthy ack recorded %d", *live.ObservedGeneration)
	}
	if live.Detail == "feels fine" {
		t.Error("a rejected ack must not record its detail")
	}

	// On the wire: 400 for the missing field, 422 for the mismatch, then 200.
	httpAck := newHTTPAck(t, s, devWatch)
	code, body := httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"healthy"}`, app, dep.Sequence))
	if code != http.StatusBadRequest || !strings.Contains(body, "observedGeneration") {
		t.Errorf("healthy without observedGeneration: %d %s", code, body)
	}
	code, body = httpAck(fmt.Sprintf(
		`{"appUuid":"%s","sequence":%d,"status":"healthy","observedGeneration":%d}`, app, dep.Sequence, wrong))
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, httpx.CodeIncompatible) {
		t.Errorf("healthy on the wrong generation: %d %s, want 422 INCOMPATIBLE", code, body)
	}
	code, body = httpAck(fmt.Sprintf(
		`{"appUuid":"%s","sequence":%d,"status":"healthy","observedGeneration":%d}`, app, dep.Sequence, gen))
	if code != http.StatusOK {
		t.Fatalf("healthy on the staged generation: %d %s", code, body)
	}
	// A healthy repeat on the wrong generation is still 422, not a silent 200: the
	// idempotent path does not short-circuit the generation rule.
	code, body = httpAck(fmt.Sprintf(
		`{"appUuid":"%s","sequence":%d,"status":"healthy","observedGeneration":%d}`, app, dep.Sequence, wrong))
	if code != http.StatusUnprocessableEntity {
		t.Errorf("repeated healthy on the wrong generation: %d %s, want 422", code, body)
	}
	healthy, err := s.dep.GetBySequence(s.ctx, devWatch, app, dep.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if healthy.Status != DeployHealthy || healthy.ObservedGeneration == nil || *healthy.ObservedGeneration != gen {
		t.Errorf("healthy row = %+v", healthy)
	}
}

// TestAckTransitionMatrixRejectsForeignSequenceWithNotFound cross-checks cases C
// and D: an out-of-order ack from another device is 404 NOT_FOUND, never a 409
// that would confirm the sequence exists.
func TestAckTransitionMatrixRejectsForeignSequenceWithNotFound(t *testing.T) {
	s, app, gen := newAckStack(t, "com.example.ack.idor")
	live := s.walkTo(t, app, gen, DeployDownloading)

	// Every device-reportable status from another device is indistinguishable.
	for _, to := range ackDeviceStatuses {
		err := s.ackSeq(devSecond, app, live.Sequence, to, int64Ptr(gen), "foreign ack")
		mustCode(t, err, httpx.CodeNotFound)
	}
	// And the same for a third device over HTTP.
	httpAck := newHTTPAck(t, s, devPhone)
	code, body := httpAck(fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`,
		app, live.Sequence))
	if code != http.StatusNotFound {
		t.Errorf("foreign device over HTTP: %d %s, want 404", code, body)
	}
}

// newHTTPAck mounts the device sync routes and returns a POST /device/ack helper
// reporting the HTTP status and body as deviceID.
func newHTTPAck(t *testing.T, s *deployStack, deviceID string) func(body string) (int, string) {
	t.Helper()
	syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
	h := newSyncHandler(syncer)
	return func(body string) (int, string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/device/ack", strings.NewReader(body))
		r = r.WithContext(httpx.WithActor(context.Background(),
			&httpx.Actor{Kind: httpx.ActorDevice, ID: deviceID}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
}
