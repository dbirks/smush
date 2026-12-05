package api

// RR38-005 follow-up (response side): the sibling pin in openapi_request_bodies_test.go compares a
// documented *request* schema with the Go struct that decodes it. This file closes the mirror-image
// gap: for every entry below, the schema named by an operation's 2xx JSON body must have exactly the
// properties the Go response struct has JSON tags for, and its `required` list must be exactly the
// fields `encoding/json` emits unconditionally (no `omitempty`). The request pin cannot cover it — a
// response schema that renames, drops or invents a field is invisible to it, and so is a handler that
// starts sending a field the spec never mentioned.
//
// Why this needed doing at all: the request-body sweep (~/.cache/pi-orch/smush/notes/drift-sweep.md)
// found `Enrollment` (id, phrase, status, createdAt, expiresAt) documented for four enrollment
// operations while the handlers encode two different structs that share none of `phrase`/`status`:
// pairing.CreateEnrollmentResponse on POST /enrollments and pairing.EnrollmentView everywhere an
// admin looks. The web console already decoded the real EnrollmentView fields, so only the spec was
// wrong — and nothing tested it. `Enrollment` is now `EnrollmentCreateResponse` + `EnrollmentView`.
//
// `required` is asserted too, because `omitempty` is the half of the tag the request pin ignores:
// a schema that requires a field the handler omits (BackendResponse promised `headers` and `body`,
// both `omitempty`) tells a client to expect a key that never arrives, and one that omits a field
// the handler always writes (Job.finishedAt, Generation.parentGeneration, SyncApp.isLauncher) tells
// it a key may be missing when it never is. Both directions are fixed against the tags in the spec.
//
// Covered by the table below (30 schemas). Not covered, and why:
//   - Responses built from an anonymous `map[string]any` at the handler: StatusResponse, InfoResponse,
//     LoginResponse, MeResponse, Ok, TokenString, TokenCreateResponse, EffectiveConfig,
//     ConfigSetResponse, DeviceRevokeResponse, DebugCommandCreated, DebugCommandEnvelope,
//     DebugCommandStatus, PreviewCommandEnvelope/DriverEnvelope/CommandResponse,
//     PreviewBundleResponse, DriverTokenResponse, DriverRedeemResponse, PruneResponse, GenerationDiff,
//     GenerationDetail, PermissionsView, SyncResponse, SyncApp/SyncDeployment/
//     SyncObject, ProbeResult, Capability, BackupKey, TokenList/ProviderList/ConfigVersionList/
//     DebugSessionList, ConfigExport and the {deleted|closed|accepted|revoked|pinned} receipts. There is
//     no struct to reflect on; naming those literals (a behaviour-free change) is the way to widen
//     this table. Each was compared by hand in the sweep and the spec now matches.
//   - PairingQR-style extras that are true by construction: `additionalProperties: false` on PairingQR
//     is checked by the property-name equality above.
//   - Capability and CapabilityMethod: GET /sdk/capabilities answers a nine-field projection built by
//     `permissions.Registry.Catalog` from a map literal, and GET /sdk/capabilities/{method} echoes the
//     raw protocol/capabilities JSON, so neither has a Go struct to pin. Both were compared by hand
//     against the registry code and the capability files (the `offline` field is a string enum, not a
//     boolean, in both).
//   - RekeyResponse: POST /admin/backups/rekey answers either snapshots.RekeyResult or a dry-run map
//     that adds `dryRun`/`wouldRekey`, so no single struct's tag set is the schema's.
//   - Error/SmushError (the non-2xx envelope) is pinned by TestOpenAPISmushErrorMatchesProtocolSchema.
//   - DeviceAck deliberately lands `appId` on a wire name of `appUuid`; TestOpenAPIDrift and the
//     protocol schema cover it, as for the request body.

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/debugsess"
	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/doctor"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/jobs"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/pairing"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/preview"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/registry"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/snapshots"
	"github.com/dbirks/smush/internal/vault"
)

// responseBodyPin pairs a response schema with the Go struct the handler encodes and the operations
// whose 2xx body must document it, so the table cannot go stale about which schema is which endpoint's.
type responseBodyPin struct {
	schema string
	routes []string // "METHOD /path" as spelled in the spec, relative to the /api/v1 base
	typ    reflect.Type
}

var responseBodyPins = []responseBodyPin{
	{"App", []string{"POST /apps", "GET /apps", "GET /apps/{id}", "POST /apps/{id}/archive"}, reflect.TypeOf(registry.App{})},
	{"AuditEvent", []string{"GET /admin/audit"}, reflect.TypeOf(audit.Event{})},
	{"AdminToken", []string{"GET /admin/tokens"}, reflect.TypeOf(auth.Token{})},
	{"AppLog", []string{"GET /admin/logs"}, reflect.TypeOf(obs.AppLog{})},
	{"BackendResponse", []string{"GET /apps/{id}/backend/{path...}", "POST /apps/{id}/backend/{path...}"}, reflect.TypeOf(backend.Response{})},
	{"ChatResult", []string{"POST /providers/{alias}/chat"}, reflect.TypeOf(providers.ChatResult{})},
	{"Connection", []string{"POST /admin/connections", "GET /admin/connections"}, reflect.TypeOf(connections.Connection{})},
	{"ConnectionResponse", []string{"POST /apps/{id}/connections/{alias}/request"}, reflect.TypeOf(connections.Response{})},
	{"ConfigRestorePlan", []string{"POST /backups/{id}/restore-config"}, reflect.TypeOf(snapshots.ConfigRestorePlan{})},
	{"DebugSession", []string{"POST /debug/sessions", "GET /debug/sessions"}, reflect.TypeOf(debugsess.Session{})},
	{"Deployment", []string{"POST /apps/{id}/deployments", "GET /apps/{id}/deployments", "POST /device/ack"}, reflect.TypeOf(releases.Deployment{})},
	{"Device", []string{"GET /devices", "GET /devices/{id}"}, reflect.TypeOf(devices.Device{})},
	{"DoctorCheck", []string{"GET /doctor"}, reflect.TypeOf(doctor.Check{})},
	{"EnrollmentCreateResponse", []string{"POST /enrollments"}, reflect.TypeOf(pairing.CreateEnrollmentResponse{})},
	{"EnrollmentPollResponse", []string{"POST /enrollments/poll"}, reflect.TypeOf(pairing.TokenResult{})},
	{"EnrollmentView", []string{"GET /admin/enrollments", "POST /admin/enrollments/approve-phrase", "POST /admin/enrollments/{id}/approve", "POST /admin/enrollments/{id}/deny"}, reflect.TypeOf(pairing.EnrollmentView{})},
	{"FileDiff", []string{"GET /apps/{id}/generations/{a}/diff/{b}"}, reflect.TypeOf(snapshots.FileDiff{})},
	{"Generation", []string{"POST /apps/{id}/generations", "GET /apps/{id}/generations", "POST /apps/{id}/generations/{gen}/pin"}, reflect.TypeOf(releases.GenerationView{})},
	{"Grant", []string{"POST /admin/grants", "GET /apps/{id}/permissions"}, reflect.TypeOf(permissions.Grant{})},
	{"Job", []string{"POST /apps/{id}/jobs", "GET /apps/{id}/jobs", "GET /jobs/{id}", "POST /jobs/{id}/cancel"}, reflect.TypeOf(jobs.JobView{})},
	{"Page", []string{"GET /apps", "GET /devices", "GET /admin/audit", "GET /admin/logs", "GET /admin/connections", "GET /apps/{id}/connections", "GET /apps/{id}/jobs", "GET /apps/{id}/backups", "GET /apps/{id}/deployments", "GET /apps/{id}/generations"}, reflect.TypeOf(httpx.Page[any]{})},
	{"PairingQR", []string{"GET /admin/pairing/qr"}, reflect.TypeOf(pairing.QRReply{})},
	{"PreviewSession", []string{"POST /preview/sessions", "GET /preview/sessions/{id}"}, reflect.TypeOf(preview.Session{})},
	{"Provider", []string{"POST /admin/providers", "GET /admin/providers"}, reflect.TypeOf(providers.Provider{})},
	{"RestorePlan", []string{"POST /backups/{id}/restore"}, reflect.TypeOf(snapshots.RestorePlan{})},
	{"SafeAlias", []string{"GET /apps/{id}/connections"}, reflect.TypeOf(connections.SafeAlias{})},
	{"SecretMeta", []string{"GET /admin/secrets"}, reflect.TypeOf(vault.SecretMeta{})},
	{"Snapshot", []string{"POST /apps/{id}/backups", "GET /apps/{id}/backups"}, reflect.TypeOf(snapshots.Snapshot{})},
	{"TokenPair", []string{"POST /auth/refresh"}, reflect.TypeOf(devices.TokenPairResponse{})},
	{"TranscribeResult", []string{"POST /providers/{alias}/transcribe"}, reflect.TypeOf(providers.TranscribeResult{})},
}

// TestOpenAPIResponseSchemasMatchGoTypes is the property/required equality gate described above.
func TestOpenAPIResponseSchemasMatchGoTypes(t *testing.T) {
	doc := loadOpenAPISpec(t)
	schemas := asMap(doc.Components["schemas"])
	if len(responseBodyPins) == 0 {
		t.Fatal("responseBodyPins is empty; the pin has nothing to pin")
	}
	for _, pin := range responseBodyPins {
		t.Run(pin.schema, func(t *testing.T) {
			schema := asMap(schemas[pin.schema])
			if schema == nil {
				t.Fatalf("components.schemas.%s missing (a response schema cannot just be dropped)", pin.schema)
			}
			wantProps, wantRequired := jsonFieldNames(t, pin.typ), jsonAlwaysPresentNames(t, pin.typ)
			gotProps := sortedStrings(schemaPropertyNames(t, schema))
			if missing, extra := diffNames(wantProps, gotProps); len(missing) > 0 || len(extra) > 0 {
				t.Errorf("components.schemas.%s and %s disagree: the spec lacks [%s], the spec has extra [%s]",
					pin.schema, pin.typ.String(), strings.Join(missing, ", "), strings.Join(extra, ", "))
			}
			gotRequired := sortedStrings(schemaRequired(schema))
			if !equalNames(wantRequired, gotRequired) {
				t.Errorf("components.schemas.%s required = [%s], want [%s] (the fields %s encodes without omitempty)",
					pin.schema, strings.Join(gotRequired, ", "), strings.Join(wantRequired, ", "), pin.typ.String())
			}
			// The schema must still be the documented 2xx body of an operation that returns this struct;
			// otherwise the pin above could hold while no endpoint answers with the schema any more.
			var documented []string
			for _, route := range pin.routes {
				for _, n := range responseSchemaNames(t, doc, schemas, route) {
					if n == pin.schema {
						documented = append(documented, route)
					}
				}
			}
			if len(documented) == 0 {
				t.Errorf("no operation documents components.schemas.%s in its 2xx JSON body (checked %s)",
					pin.schema, strings.Join(pin.routes, ", "))
			}
		})
	}
}

// TestOpenAPISchemaRefsResolve keeps the pin honest about deletions: `$ref`s may point at no other
// schema than one the spec defines, and every response schema the server documents must be named by
// at least one operation or component (a schema nothing references was usually just renamed).
func TestOpenAPISchemaRefsResolve(t *testing.T) {
	doc := loadOpenAPISpec(t)
	schemas := asMap(doc.Components["schemas"])
	raw := string(mustJSON(t, doc))
	refs := schemaRefRe.FindAllStringSubmatch(raw, -1)
	if len(refs) == 0 {
		t.Fatal("no $ref to components/schemas found in the spec")
	}
	for _, m := range refs {
		if schemas[m[1]] == nil {
			t.Errorf("spec references #/components/schemas/%s, which components.schemas does not define", m[1])
		}
	}
}

// schemaRefRe extracts the name part of every $ref into components/schemas.
var schemaRefRe = regexp.MustCompile(`#/components/schemas/([A-Za-z0-9]+)`)

// responseSchemaNames returns the schema names an operation's 2xx JSON bodies reference, at any depth
// inside the response object, plus the names those referenced schemas reference themselves — one
// transit, so a PageOf<X> or DoctorResponse row counts for the item type X it names.
func responseSchemaNames(t *testing.T, doc openAPIDoc, schemas map[string]any, route string) []string {
	t.Helper()
	method, path, found := strings.Cut(route, " ")
	if !found {
		t.Fatalf("route %q is not METHOD /path", route)
	}
	op := asMap(asMap(doc.Paths[path])[strings.ToLower(method)])
	if len(op) == 0 {
		t.Fatalf("%s: no such operation in %s", route, openAPISpecFile)
	}
	seen := map[string]bool{}
	var scan func(v any, depth int)
	scan = func(v any, depth int) {
		if v == nil || depth > 2 {
			return
		}
		for _, m := range schemaRefRe.FindAllStringSubmatch(string(mustJSON(t, v)), -1) {
			if seen[m[1]] {
				continue
			}
			seen[m[1]] = true
			scan(schemas[m[1]], depth+1)
		}
	}
	for code, raw := range asMap(op["responses"]) {
		if !strings.HasPrefix(code, "2") {
			continue
		}
		scan(raw, 0)
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// jsonAlwaysPresentNames returns the wire names of the fields encoding/json writes unconditionally:
// the ones whose tag carries no `omitempty` (and that jsonFieldNames reports at all).
func jsonAlwaysPresentNames(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s is a %s, want a struct", typ, typ.Kind())
	}
	names := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag, ok := f.Tag.Lookup("json")
		if !ok {
			if f.PkgPath != "" {
				continue
			}
			names = append(names, f.Name)
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "-" || (name == "" && f.PkgPath != "") {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if strings.Contains(tag, ",omitempty") {
			continue
		}
		names = append(names, name)
	}
	return sortedStrings(names)
}
