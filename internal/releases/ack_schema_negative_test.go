package releases

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestAckSchemaNegative is the M6-002 residual: the shape of the JSON body is
// checked against protocol/schemas/device-ack.v1.json before it is decoded into
// the Go struct, so `null` in a field the schema does not make nullable, an
// unknown field, or a UUID that is merely uuid.Parse-acceptable (braces,
// urn:uuid:, hyphen-free hex) is a 400 INVALID_ARGUMENT naming that field rather
// than a silently accepted zero value.

func ackHTTP(t *testing.T, h http.Handler, deviceID, body string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("POST", "/device/ack", strings.NewReader(body))
	r = r.WithContext(httpx.WithActor(context.Background(), &httpx.Actor{Kind: httpx.ActorDevice, ID: deviceID}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func TestAckSchemaNegative(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.ackneg")
	s.generation(app, []string{"watchos"}, "bundle", "logo.png")
	dep, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	h := newSyncHandler(NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now))

	upper := strings.ToUpper(app)
	cases := []struct {
		name  string
		body  string
		field string // substring the problem details must name
	}{
		{"null observedGeneration", `{"appUuid":"` + app + `","sequence":1,"status":"downloading","observedGeneration":null}`, "observedGeneration"},
		{"null detail", `{"appUuid":"` + app + `","sequence":1,"status":"downloading","detail":null}`, "detail"},
		{"null status", `{"appUuid":"` + app + `","sequence":1,"status":null}`, "status"},
		{"null appUuid", `{"appUuid":null,"sequence":1,"status":"downloading"}`, "appUuid"},
		{"null sequence", `{"appUuid":"` + app + `","sequence":null,"status":"downloading"}`, "sequence"},
		{"braced UUID", `{"appUuid":"{` + app + `}","sequence":1,"status":"downloading"}`, "appUuid"},
		{"urn uuid", `{"appUuid":"urn:uuid:` + app + `","sequence":1,"status":"downloading"}`, "appUuid"},
		{"hyphen-free UUID", `{"appUuid":"` + strings.ReplaceAll(app, "-", "") + `","sequence":1,"status":"downloading"}`, "appUuid"},
		{"truncated UUID", `{"appUuid":"` + strings.TrimSuffix(app, app[len(app)-5:]) + `","sequence":1,"status":"downloading"}`, "appUuid"},
		{"sequence not an integer", `{"appUuid":"` + app + `","sequence":"1","status":"downloading"}`, "sequence"},
		{"observedGeneration not an integer", `{"appUuid":"` + app + `","sequence":1,"status":"downloading","observedGeneration":"3"}`, "observedGeneration"},
		{"detail not a string", `{"appUuid":"` + app + `","sequence":1,"status":"downloading","detail":{}}`, "detail"},
		{"status not a string", `{"appUuid":"` + app + `","sequence":1,"status":true}`, "status"},
		{"unknown field", `{"appUuid":"` + app + `","sequence":1,"status":"downloading","observed_generation":3}`, "observed_generation"},
		{"missing status", `{"appUuid":"` + app + `","sequence":1}`, "status"},
		{"missing sequence", `{"status":"downloading","appUuid":"` + app + `"}`, "sequence"},
		{"missing appUuid", `{"sequence":1,"status":"downloading"}`, "appUuid"},
	}
	for _, c := range cases {
		code, body := ackHTTP(t, h, devWatch, c.body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", c.name, code, body)
			continue
		}
		if !strings.Contains(body, httpx.CodeInvalidArgument) {
			t.Errorf("%s: %d %s, want INVALID_ARGUMENT", c.name, code, body)
		}
		if !strings.Contains(body, c.field) {
			t.Errorf("%s: %d %s, want the problem to name %q", c.name, code, body, c.field)
		}
	}
	// Nothing above may have been recorded: a rejected ack leaves the deployment
	// wherever the first deploy put it.
	cur, err := s.dep.GetBySequence(s.ctx, devWatch, app, dep.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != DeployQueued {
		t.Fatalf("status after schema negatives: %s, want %s", cur.Status, DeployQueued)
	}

	// Accepts: an absent optional field and an explicit one. The canonical form in
	// upper case passes the schema too — it then fails the case-sensitive app lookup
	// with NOT_FOUND, which is proof that the ack was not rejected as malformed.
	ok := []struct {
		body string
		want int
	}{
		{fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`, app, dep.Sequence), http.StatusOK},
		{fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading","detail":"retry 1"}`, app, dep.Sequence), http.StatusOK},
		{fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"blocked","detail":"offline"}`, app, dep.Sequence), http.StatusOK},
		{fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"downloading"}`, upper, dep.Sequence), http.StatusNotFound},
	}
	for _, c := range ok {
		if code, resp := ackHTTP(t, h, devWatch, c.body); code != c.want {
			t.Errorf("ack %s: got %d %s, want %d", c.body, code, resp, c.want)
		}
	}
	// A rejected ack still answers 400 with the field named for a value the
	// schema allows but the state machine does not.
	if code, body := ackHTTP(t, h, devWatch, fmt.Sprintf(`{"appUuid":"%s","sequence":%d,"status":"queued"}`, app, dep.Sequence)); code != http.StatusBadRequest || !strings.Contains(body, "status") {
		t.Errorf("server-owned status: %d %s, want 400 naming status", code, body)
	}
}
