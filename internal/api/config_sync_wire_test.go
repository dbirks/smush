package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// TestConfigSyncWire is the AC-28 server-side wire test: app configuration travels
// admin → appconfig store → /device/sync `apps[].config` over the real HTTP stack,
// validated against the configSchema of the generation the device is actually
// deployed to. It covers
//
//  1. deploy of a configSchema-carrying release + healthy ack,
//  2. a valid admin Set surfacing in the next sync as the exact config.get payload,
//  3. an invalid admin Set refused with INVALID_ARGUMENT while the previous value
//     keeps syncing, plus rollback restoring it (with audit),
//  4. a generation whose schema the stored values violate: the sync entry for that
//     generation carries no config at all (server rule: internal/releases/sync.go
//     omits the field and logs a warning), while a device still on the older,
//     compatible generation keeps receiving it,
//  5. devices that were never deployed the app receiving no config.
//
// Contract sources: docs/ARCHITECTURE.md "Per-install config (CFG-01, AC-28)",
// internal/appconfig/{routes,service,schema}.go, internal/releases/sync.go.
// Android's host-side mirror of the same contract is
// clients/android/app/src/test/kotlin/com/smush/app/HostRepositorySyncTest.kt.

const (
	cswAppKey  = "com.example.configwire"
	cswApp2Key = "com.example.configwire.side"
	// cswSecret is a fake vault value; it must never appear in a device sync.
	cswSecret = "fake-vault-value-DO-NOT-USE-0123456789"
	cswAlias  = "wire.token"
)

// cswSchemaV1 is generation 1's configSchema: greeting/retries with defaults and one
// secret field whose value is an opaque vault alias (x-smush-secret → aliases, not values).
func cswSchemaV1() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"greeting": map[string]any{"type": "string", "default": "hello", "maxLength": 32},
			"retries":  map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "default": 3},
			"apiKey":   map[string]any{"type": "string", "x-smush-secret": "vault"},
		},
	}
}

// cswSchemaV2 is generation 2's schema: the same shape, but `greeting` grew a minLength
// of 16 and lost its default, so values stored under generation 1 ("hi", "watch-hi")
// no longer satisfy the release the device now runs.
func cswSchemaV2() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"greeting": map[string]any{"type": "string", "minLength": 16, "maxLength": 32},
			"retries":  map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "default": 3},
			"apiKey":   map[string]any{"type": "string", "x-smush-secret": "vault"},
		},
	}
}

// cswSideSchema is a second install's schema, used to prove a config never crosses app
// boundaries.
func cswSideSchema() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{"mode": map[string]any{"type": "string", "default": "auto"}},
	}
}

// cswWire is the admin-facing HTTP client of the test.
type cswWire struct {
	t      *testing.T
	client *http.Client
	base   string
	token  string
}

func (w *cswWire) raw(method, path string, body io.Reader, contentType string, headers map[string]string, want int) []byte {
	w.t.Helper()
	req, err := http.NewRequest(method, w.base+"/api/v1"+path, body)
	if err != nil {
		w.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	if resp.StatusCode != want {
		w.t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, resp.StatusCode, want, data)
	}
	return data
}

// admin issues an authenticated admin JSON call.
func (w *cswWire) admin(method, path string, body any, want int) []byte {
	w.t.Helper()
	var r io.Reader
	ct := ""
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
		ct = "application/json"
	}
	return w.raw(method, path, r, ct, map[string]string{"Authorization": "Bearer " + w.token}, want)
}

// upload creates one release generation with the given configSchema.
func (w *cswWire) upload(appUUID, appKey string, configSchema map[string]any, bundle string) {
	w.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	draft, err := json.Marshal(map[string]any{
		"appId":                appKey,
		"displayName":          appKey,
		"runtimeRange":         ">=1.0.0",
		"sdkVersion":           "1.0.0",
		"targets":              []string{"watchos"},
		"entryKind":            "script",
		"storageSchemaVersion": 1,
		"configSchema":         configSchema,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := mw.WriteField("manifestDraft", string(draft)); err != nil {
		w.t.Fatal(err)
	}
	part, err := mw.CreateFormFile("bundle", "entry.js")
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := part.Write([]byte(bundle)); err != nil {
		w.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		w.t.Fatal(err)
	}
	w.raw(http.MethodPost, "/apps/"+appUUID+"/generations", &buf, mw.FormDataContentType(),
		map[string]string{"Authorization": "Bearer " + w.token}, http.StatusCreated)
}

// deploy pushes a generation to a device and returns the deployment sequence.
func (w *cswWire) deploy(appUUID string, d *cswDevice, generation int) int64 {
	w.t.Helper()
	var dep struct {
		Sequence int64 `json:"sequence"`
	}
	if err := json.Unmarshal(w.admin(http.MethodPost, "/apps/"+appUUID+"/deployments",
		map[string]any{"deviceId": d.ID, "generation": generation}, http.StatusCreated), &dep); err != nil {
		w.t.Fatal(err)
	}
	if dep.Sequence < 1 {
		w.t.Fatalf("deployment sequence = %d", dep.Sequence)
	}
	return dep.Sequence
}

// enroll runs the device-code pairing flow and returns a usable DPoP device.
func (w *cswWire) enroll(label string) *cswDevice {
	w.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		w.t.Fatal(err)
	}
	d := &cswDevice{w: w, key: key, ID: label}
	var out struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	body, _ := json.Marshal(map[string]any{
		"publicJwk":      jose.JSONWebKey{Key: &key.PublicKey},
		"label":          label,
		"platform":       "watchos",
		"runtimeVersion": "1.0.0",
		"nonce":          "csw-" + label,
	})
	if err := json.Unmarshal(w.raw(http.MethodPost, "/enrollments", bytes.NewReader(body), "application/json", nil, http.StatusCreated), &out); err != nil {
		w.t.Fatal(err)
	}
	w.admin(http.MethodPost, "/admin/enrollments/approve-phrase", map[string]any{"phrase": out.UserPhrase}, http.StatusOK)
	var tok struct {
		DeviceID    string `json:"deviceId"`
		AccessToken string `json:"accessToken"`
	}
	poll, _ := json.Marshal(map[string]any{"deviceCode": out.DeviceCode})
	// The poll is the only device call proven without an access-token binding.
	if err := json.Unmarshal(w.raw(http.MethodPost, "/enrollments/poll", bytes.NewReader(poll), "application/json",
		map[string]string{"DPoP": d.proof(http.MethodPost, "/enrollments/poll", "")}, http.StatusOK), &tok); err != nil {
		w.t.Fatal(err)
	}
	if tok.DeviceID == "" || tok.AccessToken == "" {
		w.t.Fatalf("enrollment returned %+v", tok)
	}
	d.ID, d.Token = tok.DeviceID, tok.AccessToken
	return d
}

// cswDevice is one enrolled DPoP device.
type cswDevice struct {
	w     *cswWire
	ID    string
	Token string
	key   *ecdsa.PrivateKey
	seq   int
}

func (d *cswDevice) proof(method, path, accessToken string) string {
	d.seq++
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: d.key},
		(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &d.key.PublicKey}),
	)
	if err != nil {
		d.w.t.Fatal(err)
	}
	pathOnly, _, _ := strings.Cut(path, "?")
	claims := map[string]any{
		"jti": "csw-" + d.ID + "-" + strconv.Itoa(d.seq),
		"htm": method,
		"htu": d.w.base + "/api/v1" + pathOnly,
		"iat": time.Now().Unix(),
	}
	if accessToken != "" {
		h := sha256.Sum256([]byte(accessToken))
		claims["ath"] = base64.RawURLEncoding.EncodeToString(h[:])
	}
	raw, _ := json.Marshal(claims)
	sig, err := signer.Sign(raw)
	if err != nil {
		d.w.t.Fatal(err)
	}
	out, err := sig.CompactSerialize()
	if err != nil {
		d.w.t.Fatal(err)
	}
	return out
}

func (d *cswDevice) call(method, path string, body any, want int) []byte {
	d.w.t.Helper()
	var r io.Reader
	ct := ""
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
		ct = "application/json"
	}
	return d.w.raw(method, path, r, ct, map[string]string{
		"Authorization": "DPoP " + d.Token,
		"DPoP":          d.proof(method, path, d.Token),
	}, want)
}

// sync fetches GET /device/sync.
func (d *cswDevice) sync() []byte {
	d.w.t.Helper()
	return d.call(http.MethodGet, "/device/sync", nil, http.StatusOK)
}

// ack walks a deployment through the given statuses; the healthy one reports the
// observed generation, which nothing else does.
func (d *cswDevice) ack(appUUID string, sequence int64, statuses []string, observedGeneration int) {
	d.w.t.Helper()
	for _, status := range statuses {
		body := map[string]any{"appUuid": appUUID, "sequence": sequence, "status": status}
		if status == "healthy" {
			body["observedGeneration"] = observedGeneration
		}
		d.call(http.MethodPost, "/device/ack", body, http.StatusOK)
	}
}

// cswEntries decodes the apps array of a /device/sync payload, keyed by appUuid.
func cswEntries(t *testing.T, payload []byte) map[string]map[string]json.RawMessage {
	t.Helper()
	var resp struct {
		Apps []map[string]json.RawMessage `json:"apps"`
	}
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("decode sync payload: %v\n%s", err, payload)
	}
	out := make(map[string]map[string]json.RawMessage, len(resp.Apps))
	for _, app := range resp.Apps {
		var uuid string
		if err := json.Unmarshal(app["appUuid"], &uuid); err != nil {
			t.Fatalf("decode appUuid: %v (%s)", err, app["appUuid"])
		}
		out[uuid] = app
	}
	return out
}

// cswConfig returns the verbatim `config` JSON of one sync apps[] entry, and whether the
// key is present at all (the server omits it entirely when it withholds a config). The
// response is written compact (httpx.WriteJSON → json.Encoder, no indent), so the
// RawMessage is byte-identical to what the device parses.
func cswConfig(t *testing.T, payload []byte, appUUID string) (string, bool) {
	t.Helper()
	entry, ok := cswEntries(t, payload)[appUUID]
	if !ok {
		return "", false
	}
	raw, ok := entry["config"]
	if !ok {
		return "", false
	}
	return string(raw), true
}

// cswWantConfig renders the exact bytes apps[].config must have for one effective
// config: the syncAppConfig field order (internal/releases/sync.go:115-119) with
// Go's canonical map-key ordering, i.e. what httpx.WriteJSON emits.
func cswWantConfig(t *testing.T, version int, values map[string]any, aliases map[string]string) string {
	t.Helper()
	if aliases == nil {
		aliases = map[string]string{}
	}
	b, err := json.Marshal(struct {
		Version int               `json:"version"`
		Values  map[string]any    `json:"values"`
		Aliases map[string]string `json:"aliases"`
	}{version, values, aliases})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// cswDesiredGeneration reads deployment.desiredGeneration of one sync apps[] entry.
func cswDesiredGeneration(t *testing.T, payload []byte, appUUID string) int64 {
	t.Helper()
	entry, ok := cswEntries(t, payload)[appUUID]
	if !ok {
		t.Fatalf("sync payload has no apps[] entry for %s: %s", appUUID, payload)
	}
	var dep struct {
		DesiredGeneration int64 `json:"desiredGeneration"`
	}
	if err := json.Unmarshal(entry["deployment"], &dep); err != nil {
		t.Fatalf("decode deployment: %v (%s)", err, entry["deployment"])
	}
	return dep.DesiredGeneration
}

func TestConfigSyncWire(t *testing.T) {
	ctx := context.Background()
	s, base, _, stop := startTestServer(t, testPaths(t), nil)
	defer stop()
	token := nrsBootstrapAdminToken(t, ctx, s, "config-wire")
	w := &cswWire{t: t, client: &http.Client{Timeout: 10 * time.Second}, base: base, token: token}

	// A fake vault secret backs the x-smush-secret alias, so "no raw secret on the
	// wire" (AC-28) is a claim with something to leak.
	w.admin(http.MethodPost, "/admin/secrets", map[string]any{"name": cswAlias, "value": cswSecret}, http.StatusCreated)

	newApp := func(appKey string) string {
		t.Helper()
		var app struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.admin(http.MethodPost, "/apps", map[string]any{"appId": appKey, "name": appKey}, http.StatusCreated), &app); err != nil {
			t.Fatal(err)
		}
		if app.ID == "" {
			t.Fatalf("app %s created without id", appKey)
		}
		return app.ID
	}
	appUUID := newApp(cswAppKey)
	sideUUID := newApp(cswApp2Key)

	// A installs the config-carrying app and acks healthy; B installs it too and acks
	// healthy but never gets a device override; C is enrolled and never deployed; D is
	// deployed yet never acked healthy; side runs an unrelated schema.
	devA := w.enroll("csw-watch-a")
	devB := w.enroll("csw-phone-b")
	devC := w.enroll("csw-watch-c")
	devD := w.enroll("csw-watch-d")
	side := w.enroll("csw-phone-side")

	w.upload(appUUID, cswAppKey, cswSchemaV1(), "// config-wire generation one")
	w.upload(sideUUID, cswApp2Key, cswSideSchema(), "// config-wire side app")
	healthy := []string{"downloading", "activating", "healthy"}
	seqA1 := w.deploy(appUUID, devA, 1)
	devA.ack(appUUID, seqA1, healthy, 1)
	seqB1 := w.deploy(appUUID, devB, 1)
	devB.ack(appUUID, seqB1, healthy, 1)
	seqD := w.deploy(appUUID, devD, 1)
	devD.ack(appUUID, seqD, []string{"downloading"}, 0) // D never reports a healthy install
	seqSide := w.deploy(sideUUID, side, 1)
	side.ack(sideUUID, seqSide, healthy, 1)

	// ver tracks the version the server allocates (MAX(version)+1 per app across both
	// scopes, appconfig/service.go:allocSQL); every accepted write below bumps it.
	ver := 0
	bump := func() int {
		t.Helper()
		ver++
		return ver
	}
	set := func(deviceID string, values map[string]any) int {
		t.Helper()
		q := "?deviceId=" + deviceID
		if deviceID == "" {
			q = ""
		}
		var out struct {
			Version int `json:"version"`
		}
		if err := json.Unmarshal(w.admin(http.MethodPost, "/apps/"+appUUID+"/config"+q,
			map[string]any{"values": values}, http.StatusOK), &out); err != nil {
			t.Fatal(err)
		}
		if want := bump(); out.Version != want {
			t.Fatalf("set returned version %d, want %d", out.Version, want)
		}
		return out.Version
	}
	// appCfg is the effective config of a device with no device-scope override, i.e.
	// schema defaults merged with the newest app-level row.
	appCfg := func(v int, greeting string) string {
		return cswWantConfig(t, v, map[string]any{"greeting": greeting, "retries": 3}, map[string]string{"apiKey": cswAlias})
	}

	// ---------------------------------------------------------------- step 1 + 2
	t.Run("healthy_deploy_then_a_valid_set_reaches_the_device_verbatim", func(t *testing.T) {
		// Step 1 is the deploy + healthy ack above: without it the app has no
		// deployment row and sync would carry nothing at all.
		v1 := set("", map[string]any{"greeting": "hi", "apiKey": cswAlias})
		if v1 != 1 {
			t.Fatalf("first set version = %d", v1)
		}
		// A's sync carries the full effective config: stored greeting, the schema
		// default for the untouched retries, and the secret field separated into
		// `aliases`.
		want := cswWantConfig(t, 1, map[string]any{"greeting": "hi", "retries": float64(3)}, map[string]string{"apiKey": cswAlias})
		got, ok := cswConfig(t, devA.sync(), appUUID)
		if !ok {
			t.Fatalf("apps[].config missing after a valid app-level set: %s", devA.sync())
		}
		if got != want {
			t.Fatalf("config JSON\n got %s\nwant %s", got, want)
		}
		// Bound to that app and to the generation the device actually runs.
		if gen := cswDesiredGeneration(t, devA.sync(), appUUID); gen != 1 {
			t.Fatalf("desiredGeneration = %d, want 1", gen)
		}

		// `apps[].config` is exactly the config.get result (ARCHITECTURE, "Per-install
		// config"), so compare it to the admin-facing view field by field.
		var getResp struct {
			Values  map[string]any    `json:"values"`
			Aliases map[string]string `json:"aliases"`
			Version int               `json:"version"`
		}
		if err := json.Unmarshal(w.admin(http.MethodGet, "/apps/"+appUUID+"/config?deviceId="+devA.ID, nil, http.StatusOK), &getResp); err != nil {
			t.Fatal(err)
		}
		if getResp.Version != 1 || getResp.Values["greeting"] != "hi" || getResp.Values["retries"] != float64(3) ||
			getResp.Aliases["apiKey"] != cswAlias || getResp.Values["apiKey"] != nil {
			t.Fatalf("config.get = %+v", getResp)
		}

		// The vault value itself never rides the device wire, in any encoding.
		assertNoSecretBytes(t, "device sync after valid set", devA.sync(), secretForms(cswSecret))

		// Device override: A gets its own greeting, B keeps the app-level one, and the
		// side app never sees either (per-install isolation, CFG-01).
		set(devA.ID, map[string]any{"greeting": "watch-hi"})
		want = cswWantConfig(t, 2, map[string]any{"greeting": "watch-hi", "retries": 3}, map[string]string{"apiKey": cswAlias})
		if got, _ := cswConfig(t, devA.sync(), appUUID); got != want {
			t.Fatalf("device override not applied:\n got %s\nwant %s", got, want)
		}
		want = appCfg(1, "hi")
		if got, ok := cswConfig(t, devB.sync(), appUUID); !ok || got != want {
			t.Fatalf("device without override:\n got %q (present=%v)\nwant %s", got, ok, want)
		}
		wantSide := cswWantConfig(t, 0, map[string]any{"mode": "auto"}, nil)
		if got, ok := cswConfig(t, side.sync(), sideUUID); !ok || got != wantSide {
			t.Fatalf("side app config:\n got %q (present=%v)\nwant %s", got, ok, wantSide)
		}
		if _, leaked := cswConfig(t, side.sync(), appUUID); leaked {
			t.Fatal("side device received the main app's config")
		}
	})

	// ---------------------------------------------------------------- step 3
	t.Run("invalid_set_is_refused_and_the_previous_value_keeps_syncing", func(t *testing.T) {
		baseline, ok := cswConfig(t, devA.sync(), appUUID)
		wantBaseline := cswWantConfig(t, 2, map[string]any{"greeting": "watch-hi", "retries": 3}, map[string]string{"apiKey": cswAlias})
		if !ok || baseline != wantBaseline {
			t.Fatalf("baseline config = %q (present=%v), want %s", baseline, ok, wantBaseline)
		}

		// retries: 99 breaks the schema's maximum → the whole write is refused.
		prob := w.admin(http.MethodPost, "/apps/"+appUUID+"/config",
			map[string]any{"values": map[string]any{"retries": 99}}, http.StatusBadRequest)
		var env struct {
			Error *struct {
				Code    string `json:"code"`
				Details struct {
					Fields []struct {
						Path    string `json:"path"`
						Message string `json:"message"`
					} `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(prob, &env); err != nil {
			t.Fatal(err)
		}
		if env.Error == nil || env.Error.Code != "INVALID_ARGUMENT" {
			t.Fatalf("expected INVALID_ARGUMENT, got %s", prob)
		}
		var paths []string
		for _, f := range env.Error.Details.Fields {
			paths = append(paths, f.Path)
		}
		if len(paths) != 1 || paths[0] != "$.retries" {
			t.Fatalf("field errors = %v in %s", paths, prob)
		}

		// The refused write stored nothing: same bytes on the wire, same history in
		// both scopes (History is per-scope, appconfig/service.go:History).
		if after, ok := cswConfig(t, devA.sync(), appUUID); !ok || after != wantBaseline {
			t.Fatalf("sync after rejected set:\n got %q (present=%v)\nwant %s", after, ok, wantBaseline)
		}
		historyVersions := func(query string) []int {
			t.Helper()
			var page struct {
				Items []struct {
					Version int `json:"version"`
				} `json:"items"`
			}
			if err := json.Unmarshal(w.admin(http.MethodGet, "/apps/"+appUUID+"/config/history"+query, nil, http.StatusOK), &page); err != nil {
				t.Fatal(err)
			}
			out := make([]int, len(page.Items))
			for i, it := range page.Items {
				out[i] = it.Version
			}
			return out
		}
		if got := historyVersions(""); len(got) != 1 || got[0] != 1 {
			t.Fatalf("app-scope history = %v, want [1]", got)
		}
		if got := historyVersions("?deviceId=" + devA.ID); len(got) != 1 || got[0] != 2 {
			t.Fatalf("device-scope history = %v, want [2]", got)
		}

		// AC-28 rollback: a restore is a NEW version that puts the previous compatible
		// values back in use, observed here on B (which has no device override).
		set("", map[string]any{"greeting": "hello-there", "apiKey": cswAlias})
		if got, _ := cswConfig(t, devB.sync(), appUUID); got != appCfg(3, "hello-there") {
			t.Fatalf("after app-level set v3:\n got %s\nwant %s", got, appCfg(3, "hello-there"))
		}
		var rb struct {
			Version int `json:"version"`
		}
		if err := json.Unmarshal(w.admin(http.MethodPost, "/apps/"+appUUID+"/config/rollback",
			map[string]any{"version": 1}, http.StatusOK), &rb); err != nil {
			t.Fatal(err)
		}
		if want := bump(); rb.Version != want {
			t.Fatalf("rollback version = %d, want %d", rb.Version, want)
		}
		if got, ok := cswConfig(t, devB.sync(), appUUID); !ok || got != appCfg(4, "hi") {
			t.Fatalf("sync after rollback:\n got %q (present=%v)\nwant %s", got, ok, appCfg(4, "hi"))
		}
		// A's device override still wins over the restored app-level value.
		if got, _ := cswConfig(t, devA.sync(), appUUID); got != cswWantConfig(t, 4, map[string]any{"greeting": "watch-hi", "retries": 3}, map[string]string{"apiKey": cswAlias}) {
			t.Fatalf("override device after rollback: %s", got)
		}
		if got := historyVersions(""); len(got) != 3 || got[0] != 4 {
			t.Fatalf("app-scope history after rollback = %v, want [4 3 1]", got)
		}

		// Every accepted write is audited, and the audit trail carries no secret bytes.
		auditLog := w.admin(http.MethodGet, "/admin/audit?app="+appUUID, nil, http.StatusOK)
		var page struct {
			Items []struct {
				Action  string `json:"action"`
				Outcome string `json:"outcome"`
			} `json:"items"`
		}
		if err := json.Unmarshal(auditLog, &page); err != nil {
			t.Fatal(err)
		}
		actions := map[string]int{}
		for _, it := range page.Items {
			if it.Outcome != "ok" {
				t.Fatalf("audit event %s has outcome %q", it.Action, it.Outcome)
			}
			actions[it.Action]++
		}
		if actions["appconfig.set"] < 3 {
			t.Fatalf("appconfig.set audit events = %d (%s)", actions["appconfig.set"], auditLog)
		}
		if actions["appconfig.rollback"] < 1 {
			t.Fatalf("appconfig.rollback audit events = %d (%s)", actions["appconfig.rollback"], auditLog)
		}
		// The rejected Set is not recorded as a change (no row was written).
		assertNoSecretBytes(t, "GET /admin/audit", auditLog, secretForms(cswSecret))
	})

	// ---------------------------------------------------------------- step 4
	t.Run("generation_two_with_an_incompatible_schema_withholds_the_config", func(t *testing.T) {
		// Generation 2 raises greeting's minLength past the stored value.
		w.upload(appUUID, cswAppKey, cswSchemaV2(), "// config-wire generation two")
		seqA2 := w.deploy(appUUID, devA, 2)
		devA.ack(appUUID, seqA2, healthy, 2)

		payload := devA.sync()
		if gen := cswDesiredGeneration(t, payload, appUUID); gen != 2 {
			t.Fatalf("desiredGeneration = %d, want 2", gen)
		}
		// Server rule: the effective values fail the deployed generation's schema, so
		// syncAppFor logs "device sync: omitting config" and leaves apps[].config out of
		// the entry entirely (internal/releases/sync.go:306-323). The device therefore
		// keeps the compatible config it already cached rather than being handed one
		// that violates the release it runs.
		if got, ok := cswConfig(t, payload, appUUID); ok {
			t.Fatalf("incompatible generation must not carry a config, got %s", got)
		}
		if _, ok := cswEntries(t, payload)[appUUID]; !ok {
			t.Fatalf("the whole apps[] entry vanished instead of just the config: %s", payload)
		}

		// A device still on generation 1 is unaffected: generation 1's schema accepts
		// the stored values, so B keeps receiving them.
		if got, ok := cswConfig(t, devB.sync(), appUUID); !ok || got != appCfg(4, "hi") {
			t.Fatalf("generation-1 device config:\n got %q (present=%v)\nwant %s", got, ok, appCfg(4, "hi"))
		}

		// The omission is schema-driven, not sticky: one conforming write and the config
		// flows again for generation 2.
		set(devA.ID, map[string]any{"greeting": "hello-from-device-a"})
		want := cswWantConfig(t, 5, map[string]any{"greeting": "hello-from-device-a", "retries": 3}, map[string]string{"apiKey": cswAlias})
		if got, ok := cswConfig(t, devA.sync(), appUUID); !ok || got != want {
			t.Fatalf("config after conforming write:\n got %q (present=%v)\nwant %s", got, ok, want)
		}
	})

	// ---------------------------------------------------------------- step 5
	t.Run("devices_without_a_deployment_or_a_healthy_ack", func(t *testing.T) {
		// Never deployed: the app is absent from the payload, so no config can reach a
		// device without the install (releases/sync.go syncApps selects through the
		// deployments table only).
		payload := devC.sync()
		if _, ok := cswEntries(t, payload)[appUUID]; ok {
			t.Fatalf("undeployed device received an apps[] entry: %s", payload)
		}
		if got, ok := cswConfig(t, payload, appUUID); ok {
			t.Fatalf("undeployed device received a config: %s", got)
		}

		// Deployed but never acked healthy: the server publishes the config with the
		// deployment — apps[].config is computed from the desired generation's schema,
		// not from deployments.status (releases/sync.go:306, deployments written
		// 'queued' in releases/deploy.go:226). Applying it is the host's job, and the
		// host validates it against the schema of the release it actually activated
		// (HostRepository.cacheConfig). This assertion pins that real contract rather
		// than the intuitive one.
		got, ok := cswConfig(t, devD.sync(), appUUID)
		if !ok {
			t.Fatalf("deployed-but-unacked device received no config: %s", devD.sync())
		}
		if want := appCfg(4, "hi"); got != want {
			t.Fatalf("deployed-but-unacked device config:\n got %s\nwant %s", got, want)
		}
	})
}
