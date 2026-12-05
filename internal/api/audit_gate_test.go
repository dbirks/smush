package api

// Audit-coverage gate (SMUSH_IMPLEMENTATION_SPEC.md:181 "Audit administrative changes, denied
// grants and deploy/rollback actions without storing secret payloads").
//
// Why a gate: the console Overview reads GET /admin/audit, and at 9e768a4 a run that had logged
// in, registered three apps and published releases showed an empty trail, because every control
// plane writer except internal/appconfig, internal/permissions, internal/snapshots,
// internal/debugsess and one branch of internal/releases/deploy.go wrote no audit event. The
// requirement is per administrative change, so the failure mode is a new route nobody thought
// about. TestAuditGateAdminMutatingRoutesAreCovered enumerates the live route table (which is
// where such a route appears) and fails any mutating route of any Auth class that is neither
// covered by an audit action below nor explicitly allowlisted with a reason, so skipping the trail
// has to be a decision written into this file rather than an oversight. RR40-014 renamed it from
// TestAdminMutatingRoutesAreCovered: the gate must not look covered by a `-run Audit` selector,
// which selects only the behavioural half in audit_events_test.go — run
// `-run 'Audit|TestAuditGate'` to get both. RR40-008 made the enumeration default-deny over every
// Auth class: it used to require a row only for AuthAdmin/AuthAny plus two hard-coded AuthNone
// mints, so a new AuthDevice writer, or a second bootstrap-style AuthNone credential mint, passed
// silently. The device-facing routes that genuinely are not administration are allowlisted below
// with the reason.
//
// Two checks keep the table honest, in the spirit of internal/httpx/codes_gate_test.go:
//
//  1. The action a row claims must be a string literal in the Go package that owns the route
//     (auditActionLiteral). The table cannot assert an audit the code never writes, and deleting
//     the Record call breaks the gate. appconfig passes its action through s.set as a parameter,
//     so literals — not call-site matching — are the unit; see auditRouteCoverage for what that
//     costs (both appconfig actions are named against the one file that contains them).
//  2. The enumeration and the table must agree in both directions, so an allowlist entry cannot
//     outlive its route and quietly exempt whatever replaces it. And the enumeration may not
//     shrink silently (RR40-008): the sanity floor now sits one below the number of table rows,
//     where it used to sit 18 below the live count.
//
// Coverage here means "this route is expected to journal action X". That is a static claim: the
// behavioural half — that the events really are written and carry no secret payloads — is in
// audit_events_test.go, which hits representative routes and reads audit_events back.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

type auditCoverage struct {
	// action is the audit event this route journals, "<noun>.<verb>". Empty means allowlisted.
	action string
	// also lists further actions the same route can journal (a deploy and a rollback share one
	// route and one handler). Each is checked the same way as action.
	also []string
	// pkg is the internal/ package whose source must contain `action` as a string literal. It is
	// normally the route group's owner; where it is not, `why` says why the event is written by a
	// different package than the one that mounts the route.
	pkg string
	// why is the allowlist justification (required when action is empty), or the note that
	// explains a pkg that differs from the route group's owner (then it starts "cross-package:").
	why string
	// auth narrows which Auth classes the row covers; empty covers AuthAdmin and AuthAny.
	auth []httpx.Auth
}

// auditRouteCoverage is the whole audit policy surface in one table: every administrative route
// with its action, every exemption with its reason.
var auditRouteCoverage = map[string]auditCoverage{
	// --- registry: the app catalogue -------------------------------------------------------------
	"POST /apps": {action: "app.create", pkg: "registry"},
	// There is no app update or delete route: archive is the only lifecycle transition the API
	// exposes and it is a registry write, so app.archive is the whole "update/delete" half.
	"POST /apps/{id}/archive": {action: "app.archive", pkg: "registry"},

	// --- auth: credentials and tokens ------------------------------------------------------------
	"POST /auth/login": {action: "admin.login", also: []string{"admin.lockout"}, pkg: "auth",
		auth: []httpx.Auth{httpx.AuthNone}},
	"POST /auth/logout":              {action: "admin.logout", pkg: "auth"},
	"POST /admin/tokens":             {action: "token.create", pkg: "auth"},
	"POST /admin/tokens/{id}/revoke": {action: "token.revoke", pkg: "auth"},
	// The first-run route journals inside auth.RedeemBootstrap, where the admin it promotes is known.
	"POST /auth/bootstrap": {action: "admin.bootstrap", pkg: "auth", auth: []httpx.Auth{httpx.AuthNone},
		why: "cross-package: the api handler is a two-line call into auth.RedeemBootstrap, which journals the change where it knows the administrator it promoted"},

	// --- vault: secret material (metadata only, never values) --------------------------------------
	"POST /admin/secrets":               {action: "secret.set", pkg: "vault"},
	"POST /admin/secrets/{name}/revoke": {action: "secret.revoke", pkg: "vault"},

	// --- devices and pairing ---------------------------------------------------------------------
	"POST /devices/{id}/revoke":              {action: "device.revoke", pkg: "devices"},
	"POST /admin/enrollments/{id}/approve":   {action: "enrollment.approve", pkg: "pairing"},
	"POST /admin/enrollments/{id}/deny":      {action: "enrollment.deny", pkg: "pairing"},
	"POST /admin/enrollments/approve-phrase": {action: "enrollment.approve", pkg: "pairing"},
	// Public device-side enrollment protocol: POST /enrollments only opens a pending request and
	// POST /enrollments/poll reads it, so the administrative decision this trail must carry is the
	// approve/deny pair above. AuthNone, hence outside the enumeration anyway.
	"POST /enrollments":      {why: "device-facing enrollment start, not an administrative decision; the approve/deny that follows is audited", auth: []httpx.Auth{httpx.AuthNone}},
	"POST /enrollments/poll": {why: "device-facing polling of a pending request; writes no administrative state", auth: []httpx.Auth{httpx.AuthNone}},
	"POST /auth/refresh":     {why: "device token rotation, a device action bound to a key (S-04), not an administrative change", auth: []httpx.Auth{httpx.AuthNone}},

	// --- permissions (RR9-004: grant row and its event commit together) ----------------------------
	"POST /admin/grants":             {action: "grant.create", pkg: "permissions"},
	"POST /admin/grants/{id}/revoke": {action: "grant.revoke", pkg: "permissions"},

	// --- appconfig (settings changes) -------------------------------------------------------------
	"POST /apps/{id}/config":          {action: "appconfig.set", pkg: "appconfig"},
	"POST /apps/{id}/config/rollback": {action: "appconfig.rollback", pkg: "appconfig"},

	// --- releases: publish, pin, deploy, rollback --------------------------------------------------
	"POST /apps/{id}/generations":           {action: "release.publish", pkg: "releases"},
	"POST /apps/{id}/generations/{gen}/pin": {action: "release.pin", pkg: "releases"},
	"POST /apps/{id}/deployments":           {action: "deployment.create", also: []string{"deployment.rollback"}, pkg: "releases"},

	// --- snapshots: backup lifecycle (backup.restore/-restore-config/-prune/-rekey already existed;
	//     the rekey route journals backup.rekey-run, so that action is what the row names) ---------
	"POST /apps/{id}/backups":           {action: "backup.create", pkg: "snapshots"},
	"POST /apps/{id}/backups/prune":     {action: "backup.prune", pkg: "snapshots"},
	"POST /backups/{id}/pin":            {action: "backup.pin", pkg: "snapshots"},
	"POST /backups/{id}/restore":        {action: "backup.restore", pkg: "snapshots"},
	"POST /backups/{id}/restore-config": {action: "backup.restore-config", pkg: "snapshots"},
	"POST /admin/backups/rekey":         {action: "backup.rekey-run", pkg: "snapshots"},

	// --- debug and preview sessions ---------------------------------------------------------------
	"POST /debug/sessions":              {action: "debug.start", pkg: "debugsess"},
	"POST /debug/sessions/{id}/close":   {action: "debug.close", pkg: "debugsess"},
	"POST /preview/sessions":            {action: "preview.start", pkg: "preview"},
	"POST /preview/sessions/{id}/close": {action: "preview.close", pkg: "preview"},
	// RR40-011: minting the one-use driver token is journalled with metadata only (session id, app,
	// generation), never the token value — the same shape as token.create. Redemption, below, stays
	// exempt: it consumes a credential the trail already recorded and writes no administrative state.
	"POST /preview/sessions/{id}/driver-token": {action: "preview.driver_token", pkg: "preview"},

	// --- exemptions: device-originated state reports (AuthDevice, RR40-008) ----------------------
	// These three are mutations, so default-deny now asks for a row for each; what they report is
	// device behaviour inside state the administrative trail already brackets, which is the honest
	// reason rather than an action.
	"POST /device/ack":                  {why: "device reporting the outcome of a deployment it was instructed to install (A-03); the deployments row is that record and the instruction behind it is journalled as deployment.create/deployment.rollback", auth: []httpx.Auth{httpx.AuthDevice}},
	"POST /debug/sessions/{id}/results": {why: "device-reported result of a command inside an audited debug session; the body is a device payload", auth: []httpx.Auth{httpx.AuthDevice}},
	"POST /device/logs":                 {why: "app log lines pushed by a paired device; the app_logs store is the record, device telemetry is not an administrative change", auth: []httpx.Auth{httpx.AuthDevice}},

	// --- exemptions: app/runtime data plane inside an audited session -------------------------------
	// A debug/preview command is one interaction inside a session whose open and close are both
	// journalled, and its arguments are screen contents, coordinates and keystrokes: exactly the
	// payloads the requirement says must not be stored. The session-scoped routes below therefore
	// stay on the trail as the bracketing events, not as one row per tap.
	"POST /debug/sessions/{id}/commands":   {why: "runtime command inside an audited debug session; args are device payloads"},
	"POST /preview/sessions/{id}/commands": {why: "runtime command inside an audited preview session; args are device payloads"},
	"POST /preview/sessions/{id}/results":  {why: "device-reported result of an audited session command; body is a payload"},
	// Redemption of the driver token minted above: AuthNone, single-use, writes no administrative
	// state (the mint itself is journalled now).
	"POST /preview/driver/redeem": {why: "AuthNone redemption of the token above; writes no administrative state", auth: []httpx.Auth{httpx.AuthNone}},

	// --- exemptions: app backend and provider invocations (device data plane, not administration) --
	// These are AuthAny routes whose caller is usually a device running an app. The administrative
	// decisions behind them — which capability a device may use — are grant.create/grant.revoke and
	// the denied-evaluation trail (capability.denied) that internal/permissions already writes, and
	// the code they run is what release.publish/deployment.* journalled. Denials are audited; the
	// invocations themselves are app behaviour, one row per tap again.
	"POST /apps/{id}/backend/{path...}":   {why: "app backend invocation (device data plane); the grant behind it and its denials are audited"},
	"PUT /apps/{id}/backend/{path...}":    {why: "app backend invocation (device data plane)"},
	"PATCH /apps/{id}/backend/{path...}":  {why: "app backend invocation (device data plane)"},
	"DELETE /apps/{id}/backend/{path...}": {why: "app backend invocation (device data plane)"},
	"POST /apps/{id}/jobs":                {why: "app job submission (device data plane); the queue row is the record"},
	"POST /jobs/{id}/cancel":              {why: "app job cancellation (device data plane); the queue row state is the record"},
	"POST /providers/{alias}/chat":        {why: "inference call (device data plane); the capability grant and capability.denied events cover it"},
	"POST /providers/{alias}/transcribe":  {why: "inference call (device data plane)"},
	// Brokering one outbound call is app behaviour for an app that was granted the alias; the
	// connection itself is audited as connection.upsert/connection.delete.
	"POST /apps/{id}/connections/{alias}/request": {why: "brokered outbound call by a granted app; the connection row is audited at upsert/delete"},
	// A probe makes no change at all: it asks a configured provider whether it answers, which is
	// the same kind of read as GET /doctor. Auditing it would write a row for every console click.
	"POST /admin/providers/{alias}/probe": {why: "read-only connectivity check against a configured provider; changes no state"},

	// --- exemptions: connection/provider admin routes whose action lives in another file ----------
	"POST /admin/connections":           {action: "connection.upsert", pkg: "connections"},
	"DELETE /admin/connections/{alias}": {action: "connection.delete", pkg: "connections"},
	"POST /admin/providers":             {action: "provider.upsert", pkg: "providers"},
	"DELETE /admin/providers/{alias}":   {action: "provider.delete", pkg: "providers"},
}

// mutatingMethods are the methods the gate treats as administrative changes.
var mutatingMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

func TestAuditGateAdminMutatingRoutesAreCovered(t *testing.T) {
	s, err := New(t.Context(), Options{Paths: testPaths(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	live := map[string]httpx.Route{}
	owner := map[string]string{}
	required := map[string]bool{}
	for _, g := range s.routeGroups() {
		for _, rt := range g.routes {
			if !slices.Contains(mutatingMethods, rt.Method) {
				continue
			}
			key := rt.Method + " " + rt.Pattern
			live[key] = rt
			owner[key] = g.owner
			// RR40-008: default-deny. Every mutating route needs a row, whatever Auth class it is
			// mounted with. The previous filter (AuthAdmin/AuthAny plus two hard-coded AuthNone mints)
			// let an unseen AuthDevice or AuthNone writer through silently, and an AuthNone route that
			// mints a credential — a second bootstrap, say — is exactly the case the filter could not
			// see. A device-facing route still gets away with an allowlist row, but it has to say why
			// in this file, so the decision is at least visible and reviewable.
			required[key] = true
		}
	}

	var missing, stale, bad []string
	allowlisted := 0
	for _, cov := range auditRouteCoverage {
		if cov.action == "" {
			allowlisted++
		}
	}
	t.Logf("enumerated %d mutating routes (%d table rows, %d of them allowlisted)",
		len(required), len(auditRouteCoverage), allowlisted)
	// A guard against the gate passing because it enumerated nothing (a refactor of routeGroups or
	// a New() that quietly returns an unwired server). RR40-008: the floor used to sit 18 below the
	// live count, so an enumeration that silently dropped a third of the routes still passed. The
	// effective floor is now len(auditRouteCoverage)-1 — one below the number of routes the table
	// carries rows for, 54 of 55 today — which is the highest value that does not fail every
	// legitimate removal of a single route, and it moves with the table instead of rotting. Deleting
	// rows without deleting the routes still fails, in the stale/missing checks below. The absolute
	// floor stays as a backstop for the case where the table itself is gutted.
	if len(required) < len(auditRouteCoverage)-1 {
		t.Fatalf("enumerated only %d mutating routes against %d table rows; the route table is not wired as this gate expects",
			len(required), len(auditRouteCoverage))
	}
	if len(required) < 50 {
		t.Fatalf("enumerated only %d mutating routes (the table has 55); the route table is not wired as this gate expects", len(required))
	}
	t.Logf("%d mutating routes: %d audited, %d allowlisted",
		len(required), countAudited(required), len(required)-countAudited(required))
	for key, rt := range live {
		cov, ok := auditRouteCoverage[key]
		if !ok {
			if required[key] {
				missing = append(missing, key+" (owner "+owner[key]+", Auth "+authName(rt.Auth)+")")
			}
			continue
		}
		classes := cov.auth
		if len(classes) == 0 {
			classes = []httpx.Auth{httpx.AuthAdmin, httpx.AuthAny}
		}
		if !slices.Contains(classes, rt.Auth) {
			bad = append(bad, key+": table row does not cover the Auth class the route is mounted with ("+authName(rt.Auth)+")")
		}
		switch {
		case cov.action == "" && strings.TrimSpace(cov.why) == "":
			bad = append(bad, key+": allowlisted rows need a reason")
		case cov.action != "":
			if cov.pkg == "" {
				bad = append(bad, key+": audited rows need the package that journals the action")
			} else if cov.pkg != owner[key] && !strings.HasPrefix(cov.why, "cross-package:") {
				bad = append(bad, key+": internal/"+cov.pkg+" is not the owning package internal/"+
					owner[key]+"; say why on the row")
			}
			for _, act := range append([]string{cov.action}, cov.also...) {
				if !auditActionLiteral(t, cov.pkg, act) {
					bad = append(bad, key+": claims action "+act+" but internal/"+cov.pkg+" has no such string literal")
				}
			}
		}
	}
	for key := range auditRouteCoverage {
		if _, ok := live[key]; !ok {
			stale = append(stale, key)
		}
	}
	if len(missing) > 0 {
		t.Errorf("mutating routes with no audit coverage row (add an action or an allowlist reason to auditRouteCoverage):\n  %s",
			strings.Join(sortedForGate(missing), "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("auditRouteCoverage rows for routes that no longer exist:\n  %s", strings.Join(sortedForGate(stale), "\n  "))
	}
	if len(bad) > 0 {
		t.Errorf("auditRouteCoverage rows that do not describe the code:\n  %s", strings.Join(sortedForGate(bad), "\n  "))
	}
}

// auditActionLiteral reports whether internal/pkg holds action as a Go string literal, reading
// the package's non-test files with go/ast so a mention in a comment cannot satisfy the gate.
func auditActionLiteral(t *testing.T, pkg, action string) bool {
	t.Helper()
	if pkg == "" {
		return false
	}
	dir := filepath.Join("..", pkg)
	var found bool
	fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, perr := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, path), nil, 0)
		if perr != nil {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v := strings.Trim(lit.Value, "`\"")
			if v == action {
				found = true
				return false
			}
			return true
		})
		return nil
	})
	return found
}

// authName names an Auth class for failure messages.
func authName(a httpx.Auth) string {
	switch a {
	case httpx.AuthAdmin:
		return "AuthAdmin"
	case httpx.AuthAny:
		return "AuthAny"
	case httpx.AuthDevice:
		return "AuthDevice"
	}
	return "AuthNone"
}

func sortedForGate(in []string) []string {
	out := append([]string(nil), in...)
	slices.Sort(out)
	return out
}

// countAudited counts required routes whose table row names an action rather than a reason.
// RR40-011 added preview.driver_token to that set: a credential mint can be journalled with
// metadata only, which is how the driver token got a trail without its value ever appearing in one.
func countAudited(required map[string]bool) int {
	n := 0
	for key := range required {
		if cov, ok := auditRouteCoverage[key]; ok && cov.action != "" {
			n++
		}
	}
	return n
}
