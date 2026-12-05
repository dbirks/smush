package api

// RR38-005: request-body pin. api/openapi.json is hand-maintained, and until now nothing compared a
// documented request schema to the Go type the handler decodes: TestOpenAPIDrift checks METHOD+path,
// annotations and `$ref` shape, so a spec edit that renamed or dropped a property — or a handler edit
// that renamed a JSON tag — could re-open exactly the RR36-001 symptom (a documented field the server
// does not accept, or the reverse) with every gate green. Below that gap closes: for each entry of the
// table, the schema the operation's `requestBody` names must have exactly the properties the Go struct
// has JSON tags for, in both directions.
//
// The table can only hold request bodies whose handler decodes into a *named, exported* Go type, since
// that is what `reflect` can reach from this package. Responses are pinned by its sibling,
// openapi_response_bodies_test.go, which covers the 2xx bodies this one cannot see (that sweep is where
// the `Enrollment` schema found in the drift notes turned out to describe no Go struct at all).
//
// Covered (6): DeploymentCreateRequest (internal/releases — a named type it gained for this test),
// ChatRequest and Provider (internal/providers), Connection and ConnectionRequest
// (internal/connections), and EnrollmentCreateRequest (`pairing.CreateEnrollmentRequest`, already
// exported). The enrollment row was the last to land: api/openapi.json used to document `jwk` plus a
// `features` field the handler has never read, while the Go handler and both shipped clients (Android
// `ApiClient.enroll`, Apple `EnrollmentStartRequest`) send `publicJwk` and `nonce` — the RR36-001
// symptom in the other direction. The spec now describes the wire, and
// `TestOpenAPIEnrollmentCreateContract` pins its required set and platform enum.
//
// Not covered, and why. Anonymous struct literals at the handler: LoginRequest, RefreshRequest,
// BootstrapRequest, DeviceRevokeRequest, GrantRequest, AppCreateRequest, ConfigSetRequest,
// ConfigRollbackRequest, TokenCreateRequest, EnrollmentPollRequest, EnrollmentApproveByPhraseRequest,
// Preview*Request, Debug*Request, DeviceLogBatch and the generation-pin body — there is no type here
// to reflect on, so naming those literals is the cheap way to widen this table. Package-private types:
// SecretSetRequest (`vault.setRequest`), JobSubmitRequest (`jobs.submitBody`), SnapshotCreateRequest,
// RestoreRequest and the backup pin/prune/config-rollback bodies (`snapshots.*Request`). Special
// cases:
// DeviceAck is `releases.Ack`, which is exported but decoded field-by-field by `decodeAckBody` against
// protocol/schemas/device-ack.v1.json, where the wire name `appUuid` deliberately lands on the `appId`
// tag — tag equality is the wrong assertion there.

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/pairing"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/releases"
)

// requestBodyPin pairs a spec schema with the Go struct that receives it and the operation that
// documents that pairing, so the table cannot go stale about which body uses which schema.
type requestBodyPin struct {
	schema string
	route  string // "METHOD /path", relative to the /api/v1 base like every spec path
	typ    reflect.Type
}

var requestBodyPins = []requestBodyPin{
	{"DeploymentCreateRequest", "POST /apps/{id}/deployments", reflect.TypeOf(releases.DeploymentCreateRequest{})},
	{"ChatRequest", "POST /providers/{alias}/chat", reflect.TypeOf(providers.ChatRequest{})},
	{"Provider", "POST /admin/providers", reflect.TypeOf(providers.Provider{})},
	{"Connection", "POST /admin/connections", reflect.TypeOf(connections.Connection{})},
	{"ConnectionRequest", "POST /apps/{id}/connections/{alias}/request", reflect.TypeOf(connections.Request{})},
	{"EnrollmentCreateRequest", "POST /enrollments", reflect.TypeOf(pairing.CreateEnrollmentRequest{})},
}

// TestOpenAPIRequestSchemasMatchGoTypes is the property-name equality gate described above.
func TestOpenAPIRequestSchemasMatchGoTypes(t *testing.T) {
	doc := loadOpenAPISpec(t)
	schemas := asMap(doc.Components["schemas"])
	if len(requestBodyPins) == 0 {
		t.Fatal("requestBodyPins is empty; the pin has nothing to pin")
	}
	for _, pin := range requestBodyPins {
		t.Run(pin.schema, func(t *testing.T) {
			method, path, found := strings.Cut(pin.route, " ")
			if !found {
				t.Fatalf("route %q is not METHOD /path", pin.route)
			}
			op := asMap(asMap(doc.Paths[path])[strings.ToLower(method)])
			if len(op) == 0 {
				t.Fatalf("%s: no such operation in %s", pin.route, openAPISpecFile)
			}
			ref := requestBodyRef(op)
			if want := "#/components/schemas/" + pin.schema; ref != want {
				t.Errorf("%s: requestBody $ref = %q, want %q", pin.route, ref, want)
			}
			schema := asMap(schemas[pin.schema])
			if schema == nil {
				t.Fatalf("components.schemas.%s missing", pin.schema)
			}
			want := jsonFieldNames(t, pin.typ)
			got := sortedStrings(schemaPropertyNames(t, schema))
			if missing, extra := diffNames(want, got); len(missing) > 0 || len(extra) > 0 {
				t.Errorf("components.schemas.%s and %s disagree: the spec lacks [%s], the spec has extra [%s]",
					pin.schema, pin.typ.String(), strings.Join(missing, ", "), strings.Join(extra, ", "))
			}
		})
	}
}

// TestOpenAPIDeploymentCreateContract pins the two facts of RR36-001 that field-name equality alone
// would not catch: the body's required set, and the 409 that carries the migration-approval conflict.
func TestOpenAPIDeploymentCreateContract(t *testing.T) {
	doc := loadOpenAPISpec(t)
	op := asMap(asMap(doc.Paths["/apps/{id}/deployments"])["post"])
	if len(op) == 0 {
		t.Fatal("POST /apps/{id}/deployments missing from the spec")
	}
	schema := asMap(asMap(doc.Components["schemas"])["DeploymentCreateRequest"])
	if len(schema) == 0 {
		t.Fatal("components.schemas.DeploymentCreateRequest missing")
	}
	if got, want := sortedStrings(schemaRequired(schema)), []string{"deviceId", "generation"}; !equalNames(got, want) {
		t.Errorf("DeploymentCreateRequest required = %v, want %v", got, want)
	}
	responses := asMap(op["responses"])
	ref, _ := asMap(responses["409"])["$ref"].(string)
	if want := "#/components/responses/MigrationApprovalConflict"; ref != want {
		t.Errorf("POST /apps/{id}/deployments 409 $ref = %q, want %q (the G-02 downgrade answer; "+
			"deleting it would silently undo RR36-001)", ref, want)
	}
	if asMap(doc.Components["responses"])["MigrationApprovalConflict"] == nil {
		t.Error("components.responses.MigrationApprovalConflict missing")
	}
}

// TestOpenAPIEnrollmentCreateContract pins the two enrollment facts that property-name equality alone
// would not catch (the original drift was partly a required-set lie): every property is required by
// `CreateEnrollment`'s validation, and `platform` accepts the enum the handler's `validPlatforms` set
// carries — which includes the non-shipping `preview` and `test` hosts.
func TestOpenAPIEnrollmentCreateContract(t *testing.T) {
	doc := loadOpenAPISpec(t)
	op := asMap(asMap(doc.Paths["/enrollments"])["post"])
	if len(op) == 0 {
		t.Fatal("POST /enrollments missing from the spec")
	}
	schema := asMap(asMap(doc.Components["schemas"])["EnrollmentCreateRequest"])
	if len(schema) == 0 {
		t.Fatal("components.schemas.EnrollmentCreateRequest missing")
	}
	want := []string{"label", "nonce", "platform", "publicJwk", "runtimeVersion"}
	if got := sortedStrings(schemaRequired(schema)); !equalNames(got, want) {
		t.Errorf("EnrollmentCreateRequest required = %v, want %v (the handler rejects each one when absent)", got, want)
	}
	enum, _ := asSliceStrings(asMap(asMap(schema["properties"])["platform"]))
	if want := []string{"watchos", "ios", "android", "preview", "test"}; !equalNames(enum, want) {
		t.Errorf("EnrollmentCreateRequest platform enum = %v, want %v (pairing.validPlatforms)", enum, want)
	}
}

// asSliceStrings returns a schema property's `enum` entries as strings.
func asSliceStrings(schema map[string]any) ([]string, bool) {
	list, ok := schema["enum"].([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// jsonFieldNames returns the wire names of a struct type's JSON-visible fields: the tag name before
// any comma, or the Go field name where the tag gives none. `json:"-"` is skipped; embedded fields and
// unexported fields are refused rather than guessed at, so the result can never silently under-report.
func jsonFieldNames(t *testing.T, typ reflect.Type) []string {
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
		if f.Anonymous {
			t.Fatalf("%s.%s is embedded; this pin does not resolve embedded fields", typ, f.Name)
		}
		if f.PkgPath != "" {
			continue // unexported: encoding/json cannot see it, so neither can the spec
		}
		tag, ok := f.Tag.Lookup("json")
		if !ok {
			names = append(names, f.Name)
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
	}
	return sortedStrings(names)
}

// schemaPropertyNames returns a schema object's `properties` keys.
func schemaPropertyNames(t *testing.T, schema map[string]any) []string {
	t.Helper()
	props := asMap(schema["properties"])
	if props == nil {
		t.Fatalf("schema has no properties object: %s", renderSchema(schema))
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	return names
}

// schemaRequired returns a schema object's `required` entries as strings.
func schemaRequired(schema map[string]any) []string {
	list, _ := schema["required"].([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// requestBodyRef resolves the operation's JSON-body schema $ref ("" when it is an inline schema).
func requestBodyRef(op map[string]any) string {
	body := asMap(op["requestBody"])
	media := asMap(asMap(body["content"])["application/json"])
	ref, _ := asMap(media["schema"])["$ref"].(string)
	return ref
}

func diffNames(want, got []string) (missing, extra []string) {
	inGot := map[string]bool{}
	inWant := map[string]bool{}
	for _, n := range got {
		inGot[n] = true
	}
	for _, n := range want {
		inWant[n] = true
		if !inGot[n] {
			missing = append(missing, n)
		}
	}
	for _, n := range got {
		if !inWant[n] {
			extra = append(extra, n)
		}
	}
	return missing, extra
}

func equalNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// renderSchema renders a schema for a failure message; it exists so the helper above cannot panic.
func renderSchema(schema map[string]any) string {
	raw, err := json.Marshal(schema)
	if err != nil {
		return "<unencodable schema>"
	}
	if len(raw) > 200 {
		raw = raw[:200]
	}
	return string(raw)
}
