package api

// P-05 acceptance: one server, many devices. Two enrolled devices of the same
// server must each see their own grants, config and deployment state, and one
// device's credential must never be able to act as the other. Server-side wire
// test only: everything goes through the HTTP surface with real DPoP clients.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
)

// mdDevice is one enrolled device with its own key pair, access token and DPoP
// proof counter. A fresh key per device is what makes the isolation assertions
// meaningful: the proof of possession, not the bearer token, identifies the peer.
type mdDevice struct {
	t    *testing.T
	base string
	ID   string
	Key  *ecdsa.PrivateKey

	token  string
	jtiSeq int
}

// mdProof signs a DPoP proof with an explicit key, so a test can deliberately
// pair one device's access token with another device's key.
func mdProof(t *testing.T, key *ecdsa.PrivateKey, base, method, path, accessToken string) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &key.PublicKey}),
	)
	if err != nil {
		t.Fatal(err)
	}
	pathOnly, _, _ := strings.Cut(path, "?")
	claims := map[string]any{
		"jti": uuid.NewString(),
		"htm": method,
		"htu": base + "/api/v1" + pathOnly,
		"iat": time.Now().Unix(),
	}
	if accessToken != "" {
		h := sha256.Sum256([]byte(accessToken))
		claims["ath"] = base64.RawURLEncoding.EncodeToString(h[:])
	}
	raw, _ := json.Marshal(claims)
	sig, err := signer.Sign(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (d *mdDevice) proof(method, path, accessToken string) string {
	d.t.Helper()
	d.jtiSeq++
	return mdProof(d.t, d.Key, d.base, method, path, accessToken)
}

// mdEnroll runs the full pairing handshake for one device: /enrollments, admin
// phrase approval, then /enrollments/poll with a proof bound to that device's key.
func mdEnroll(t *testing.T, base string, call func(method, path string, body any, headers map[string]string, want int) []byte,
	admin map[string]string, label, platform string) *mdDevice {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d := &mdDevice{t: t, base: base, Key: key}
	var enroll struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	if err := json.Unmarshal(call("POST", "/enrollments", map[string]any{
		"publicJwk":      jose.JSONWebKey{Key: &key.PublicKey},
		"label":          label,
		"platform":       platform,
		"runtimeVersion": "1.0.0",
		"nonce":          "md-nonce-" + label,
	}, nil, http.StatusCreated), &enroll); err != nil {
		t.Fatal(err)
	}
	call("POST", "/admin/enrollments/approve-phrase", map[string]any{"phrase": enroll.UserPhrase}, admin, http.StatusOK)
	var dev struct {
		DeviceID    string `json:"deviceId"`
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(call("POST", "/enrollments/poll", map[string]any{"deviceCode": enroll.DeviceCode},
		map[string]string{"DPoP": d.proof("POST", "/enrollments/poll", "")}, http.StatusOK), &dev); err != nil {
		t.Fatal(err)
	}
	if dev.DeviceID == "" || dev.AccessToken == "" {
		t.Fatalf("enroll %s returned no identity: %+v", label, dev)
	}
	d.ID = dev.DeviceID
	d.token = dev.AccessToken
	return d
}

// mdUploadGeneration publishes generation 1 of the app: entry bundle, backend
// module with one declared job kind, and a config schema so per-device config
// overrides show up in /device/sync.
func mdUploadGeneration(t *testing.T, client *http.Client, base, adminToken, appID, appKey string) {
	t.Helper()
	draft, _ := json.Marshal(map[string]any{
		"appId":                 appKey,
		"runtimeRange":          ">=1.0.0",
		"sdkVersion":            "1.0.0",
		"targets":               []string{"watchos", "ios"},
		"entryKind":             "script",
		"storageSchemaVersion":  1,
		"requestedCapabilities": []string{"ai.chat", "jobs.submit"},
		"configSchema": map[string]any{
			"type":       "object",
			"properties": map[string]any{"theme": map[string]any{"type": "string"}},
		},
		"backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": "note", "safeToRetry": true}}},
	})
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("manifestDraft", string(draft)); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"bundle":  []byte("export default function main(){return null}\n"),
		"backend": []byte("globalThis.__smushBackend = {jobs:{note: async (input) => ({echo: input})}};"),
	} {
		p, err := w.CreateFormFile(name, name+".js")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", base+"/api/v1/apps/"+appID+"/generations", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload generation: %d %s", resp.StatusCode, raw)
	}
}

// mdSync is the part of the /device/sync payload this test reasons about.
type mdSync struct {
	ServerID string `json:"serverId"`
	Apps     []struct {
		AppUUID    string `json:"appUuid"`
		Deployment struct {
			Sequence          int64 `json:"sequence"`
			DesiredGeneration int64 `json:"desiredGeneration"`
		} `json:"deployment"`
		Config *struct {
			Version int            `json:"version"`
			Values  map[string]any `json:"values"`
		} `json:"config"`
	} `json:"apps"`
	Grants []struct {
		AppID      string `json:"appId"`
		Capability string `json:"capability"`
		Decision   string `json:"decision"`
	} `json:"grants"`
}

func mdDecodeSync(t *testing.T, raw []byte) mdSync {
	t.Helper()
	var v mdSync
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode sync payload: %v (%s)", err, raw)
	}
	return v
}

// mdGrant reports whether the sync grants array carries capability for appId.
func (v mdSync) mdGrant(appID, capability string) bool {
	for _, g := range v.Grants {
		if g.AppID == appID && g.Capability == capability && g.Decision == "allow" {
			return true
		}
	}
	return false
}

func (v mdSync) mdApp(appID string) (int64, map[string]any, bool) {
	for _, a := range v.Apps {
		if a.AppUUID == appID {
			var values map[string]any
			if a.Config != nil {
				values = a.Config.Values
			}
			return a.Deployment.Sequence, values, true
		}
	}
	return 0, nil, false
}

// mdDeployments decodes GET /apps/{id}/deployments into deviceId+sequence -> status.
func mdDeployments(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	var page struct {
		Items []struct {
			DeviceID string `json:"deviceId"`
			Sequence int64  `json:"sequence"`
			Status   string `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode deployments: %v (%s)", err, raw)
	}
	out := map[string]string{}
	for _, it := range page.Items {
		out[fmt.Sprintf("%s/%d", it.DeviceID, it.Sequence)] = it.Status
	}
	return out
}

func TestMultiDeviceIsolation(t *testing.T) {
	ctx := context.Background()
	s, base, _, stop := startTestServer(t, testPaths(t), nil)
	defer stop()
	adminToken := nrsBootstrapAdminToken(t, ctx, s, "multidevice")
	client := &http.Client{Timeout: 15 * time.Second}
	do := newNrsDoHTTP(t, client)

	raw := func(method, path string, body any, headers map[string]string, want int) (int, []byte) {
		t.Helper()
		return do(nrsJSONRequest(method, path, body, headers, base, want))
	}
	call := func(method, path string, body any, headers map[string]string, want int) []byte {
		t.Helper()
		_, b := raw(method, path, body, headers, want)
		return b
	}
	admin := map[string]string{"Authorization": "Bearer " + adminToken}
	appKey := "com.example.multidevice"
	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(call("POST", "/apps", map[string]any{"appId": appKey, "name": "MultiDevice"}, admin, http.StatusCreated), &app); err != nil {
		t.Fatal(err)
	}
	mdUploadGeneration(t, client, base, adminToken, app.ID, appKey)

	// --- 1. one server, two devices, separate keys and separate DPoP clients.
	devA := mdEnroll(t, base, call, admin, "watch-a", "watchos")
	devB := mdEnroll(t, base, call, admin, "watch-b", "ios")
	if devA.ID == devB.ID {
		t.Fatalf("both enrollments returned the same device id %q", devA.ID)
	}
	device := func(d *mdDevice, method, path string, body any, want int) []byte {
		t.Helper()
		return call(method, path, body, map[string]string{
			"Authorization": "DPoP " + d.token,
			"DPoP":          d.proof(method, path, d.token),
		}, want)
	}
	syncRaw := func(d *mdDevice) []byte {
		t.Helper()
		return device(d, "GET", "/device/sync", nil, http.StatusOK)
	}
	sync := func(d *mdDevice) mdSync {
		t.Helper()
		return mdDecodeSync(d.t, syncRaw(d))
	}
	ack := func(d *mdDevice, sequence int64, status string, generation int64, want int) {
		t.Helper()
		body := map[string]any{"appUuid": app.ID, "sequence": sequence, "status": status}
		if generation > 0 {
			body["observedGeneration"] = generation
		}
		device(d, "POST", "/device/ack", body, want)
	}
	deploy := func(d *mdDevice) int64 {
		t.Helper()
		var dep struct {
			Sequence int64 `json:"sequence"`
		}
		if err := json.Unmarshal(call("POST", "/apps/"+app.ID+"/deployments",
			map[string]any{"deviceId": d.ID, "generation": 1}, admin, http.StatusCreated), &dep); err != nil {
			t.Fatal(err)
		}
		return dep.Sequence
	}
	history := func(deviceID string) map[string]string {
		t.Helper()
		q := "/apps/" + app.ID + "/deployments"
		if deviceID != "" {
			q += "?deviceId=" + deviceID
		}
		return mdDeployments(t, call("GET", q, nil, admin, http.StatusOK))
	}

	seqA := deploy(devA)
	if seqA != 1 {
		t.Fatalf("device A first deployment sequence = %d, want 1", seqA)
	}
	if got := deploy(devB); got != 1 {
		t.Fatalf("device B first deployment sequence = %d, want 1", got)
	}
	// A second deployment to B only, so the two devices' live sequences differ and
	// a cross-device ack cannot be mistaken for a coincidence of numbering.
	seqB := deploy(devB)
	if seqB != 2 {
		t.Fatalf("device B second deployment sequence = %d, want 2", seqB)
	}

	// --- 3. each sync carries only that device's own deployments, and one
	// device's ack does not move the other's status.
	ack(devA, seqA, "downloading", 0, http.StatusOK)
	ack(devA, seqA, "activating", 0, http.StatusOK)
	ack(devA, seqA, "healthy", 1, http.StatusOK)

	syncA := sync(devA)
	syncB := sync(devB)
	if syncA.ServerID == "" || syncA.ServerID != syncB.ServerID {
		t.Fatalf("both devices must report one server id, got %q vs %q", syncA.ServerID, syncB.ServerID)
	}
	if len(syncA.Apps) != 1 || len(syncB.Apps) != 1 {
		t.Fatalf("each device must list exactly its own app, got %d and %d entries", len(syncA.Apps), len(syncB.Apps))
	}
	gotA, _, okA := syncA.mdApp(app.ID)
	gotB, _, okB := syncB.mdApp(app.ID)
	if !okA || !okB {
		t.Fatalf("both devices must see the deployed app: A=%v B=%v", syncA.Apps, syncB.Apps)
	}
	if gotA != seqA {
		t.Fatalf("device A sync sequence = %d, want its own %d (not B's %d)", gotA, seqA, seqB)
	}
	if gotB != seqB {
		t.Fatalf("device B sync sequence = %d, want its own %d (not A's %d)", gotB, seqB, seqA)
	}
	hist := history("")
	if hist[fmt.Sprintf("%s/%d", devA.ID, seqA)] != "healthy" {
		t.Fatalf("device A deployment status = %q, want healthy (whole history: %v)", hist[fmt.Sprintf("%s/%d", devA.ID, seqA)], hist)
	}
	for _, key := range []string{fmt.Sprintf("%s/1", devB.ID), fmt.Sprintf("%s/2", devB.ID)} {
		if st := hist[key]; st != "queued" {
			t.Fatalf("device A's ack changed device B: %s status = %q, want untouched %q", key, st, "queued")
		}
	}

	// --- 2. per-device grants: ai.chat for A only.
	call("POST", "/admin/grants", map[string]any{
		"appId": app.ID, "deviceId": devA.ID, "capability": "ai.chat", "decision": "allow", "confirm": true,
	}, admin, http.StatusCreated)

	syncA, syncB = sync(devA), sync(devB)
	if !syncA.mdGrant(app.ID, "ai.chat") {
		t.Fatalf("device A sync must carry its own ai.chat grant: %s", syncRaw(devA))
	}
	if syncB.mdGrant(app.ID, "ai.chat") {
		t.Fatalf("device B must not see A's per-device ai.chat grant: %+v", syncB.Grants)
	}
	matrixReason := func(deviceID, method string) string {
		t.Helper()
		var view struct {
			Matrix []struct {
				Method  string `json:"method"`
				Allowed bool   `json:"allowed"`
				Reason  string `json:"reason"`
			} `json:"matrix"`
		}
		b := call("GET", "/apps/"+app.ID+"/permissions?deviceId="+deviceID, nil, admin, http.StatusOK)
		if err := json.Unmarshal(b, &view); err != nil {
			t.Fatalf("decode permission matrix: %v (%s)", err, b)
		}
		for _, m := range view.Matrix {
			if m.Method == method {
				return m.Reason
			}
		}
		t.Fatalf("matrix has no %s entry: %s", method, b)
		return ""
	}
	if r := matrixReason(devA.ID, "ai.chat"); r != "granted" {
		t.Fatalf("ai.chat matrix reason for device A = %q, want granted", r)
	}
	if r := matrixReason(devB.ID, "ai.chat"); r != "no-grant" {
		t.Fatalf("ai.chat matrix reason for device B = %q, want no-grant (A's grant leaked)", r)
	}

	// --- 2b. per-device config: one server-wide value, one A-only override.
	call("POST", "/apps/"+app.ID+"/config", map[string]any{"values": map[string]any{"theme": "dark"}}, admin, http.StatusOK)
	call("POST", "/apps/"+app.ID+"/config?deviceId="+devA.ID, map[string]any{"values": map[string]any{"theme": "light"}}, admin, http.StatusOK)
	syncA, syncB = sync(devA), sync(devB)
	_, valsA, _ := syncA.mdApp(app.ID)
	_, valsB, _ := syncB.mdApp(app.ID)
	if fmt.Sprint(valsA["theme"]) != "light" {
		t.Fatalf("device A sync config theme = %v, want its own override light", valsA["theme"])
	}
	if fmt.Sprint(valsB["theme"]) != "dark" {
		t.Fatalf("device B sync config theme = %v, want the server-wide dark (A's override leaked: %v)", valsB["theme"], valsA)
	}

	// --- 4. A's credential cannot act as B.
	// B's live deployment sequence, acked with A's key/token: no such row for A.
	ack(devA, seqB, "healthy", 1, http.StatusNotFound)
	// A's access token signed over by B's key: the proof must not authenticate.
	if st, _ := raw("GET", "/device/sync", nil, map[string]string{
		"Authorization": "DPoP " + devA.token,
		"DPoP":          mdProof(t, devB.Key, base, "GET", "/device/sync", devA.token),
	}, -1); st != http.StatusUnauthorized {
		t.Fatalf("A's token with B's DPoP key: status=%d want 401", st)
	}
	// B's token signed over by A's key, symmetrically.
	if st, _ := raw("GET", "/device/sync", nil, map[string]string{
		"Authorization": "DPoP " + devB.token,
		"DPoP":          mdProof(t, devA.Key, base, "GET", "/device/sync", devB.token),
	}, -1); st != http.StatusUnauthorized {
		t.Fatalf("B's token with A's DPoP key: status=%d want 401", st)
	}
	// B is still healthy-and-its-own after the refused ack.
	ack(devB, seqB, "downloading", 0, http.StatusOK)
	ack(devB, seqB, "activating", 0, http.StatusOK)
	ack(devB, seqB, "healthy", 1, http.StatusOK)
	if hist := history(""); hist[fmt.Sprintf("%s/%d", devB.ID, seqB)] != "healthy" ||
		hist[fmt.Sprintf("%s/%d", devA.ID, seqA)] != "healthy" ||
		hist[fmt.Sprintf("%s/1", devB.ID)] != "queued" {
		t.Fatalf("per-device ack state did not stay independent: %v", history(""))
	}

	// --- 5. jobs: A's job is not B's to read.
	call("POST", "/admin/grants", map[string]any{
		"appId": app.ID, "deviceId": devA.ID, "capability": "jobs.submit", "decision": "allow", "confirm": true,
	}, admin, http.StatusCreated)
	var jobA struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(device(devA, "POST", "/apps/"+app.ID+"/jobs",
		map[string]any{"type": "note", "idempotencyKey": "md-a-1", "payload": map[string]any{"from": "A"}},
		http.StatusCreated), &jobA); err != nil {
		t.Fatal(err)
	}
	if jobA.ID == "" {
		t.Fatalf("device A job submit returned no id: %+v", jobA)
	}
	var readBack struct {
		ID    string `json:"id"`
		AppID string `json:"appId"`
	}
	if err := json.Unmarshal(device(devA, "GET", "/jobs/"+jobA.ID+"?app="+app.ID, nil, http.StatusOK), &readBack); err != nil {
		t.Fatal(err)
	}
	if readBack.ID != jobA.ID {
		t.Fatalf("device A read back %q, submitted %q", readBack.ID, jobA.ID)
	}
	st, body := raw("GET", "/jobs/"+jobA.ID+"?app="+app.ID, nil, map[string]string{
		"Authorization": "DPoP " + devB.token,
		"DPoP":          devB.proof("GET", "/jobs/"+jobA.ID+"?app="+app.ID, devB.token),
	}, -1)
	if st == http.StatusOK {
		t.Fatalf("device B read device A's job (200): %s", body)
	}
	if st != http.StatusForbidden && st != http.StatusNotFound {
		t.Fatalf("device B reading A's job: status=%d body=%s, want 403 or 404", st, body)
	}
	t.Logf("cross-device job read refused with %d: %s", st, body)

	// Residual-risk probe (not an assertion): the job queue keys reads by app, not
	// device, so cross-device job isolation rests on the per-device grant above.
	// With a server-wide grant for the same capability, record what B can see.
	call("POST", "/admin/grants", map[string]any{
		"appId": app.ID, "capability": "jobs.submit", "decision": "allow", "confirm": true,
	}, admin, http.StatusCreated)
	probeStatus, probeBody := raw("GET", "/jobs/"+jobA.ID+"?app="+app.ID, nil, map[string]string{
		"Authorization": "DPoP " + devB.token,
		"DPoP":          devB.proof("GET", "/jobs/"+jobA.ID+"?app="+app.ID, devB.token),
	}, -1)
	t.Logf("probe: with a per-app jobs.submit grant, device B GET of A's job returned %d: %s", probeStatus, probeBody)

	// --- 4b. revoking A leaves B untouched.
	call("POST", "/devices/"+devA.ID+"/revoke", map[string]any{"confirm": true}, admin, http.StatusOK)
	if st, _ := raw("GET", "/device/sync", nil, map[string]string{
		"Authorization": "DPoP " + devA.token,
		"DPoP":          devA.proof("GET", "/device/sync", devA.token),
	}, -1); st != http.StatusUnauthorized {
		t.Fatalf("revoked device A sync: status=%d want 401", st)
	}
	after := sync(devB)
	if len(after.Apps) != 1 {
		t.Fatalf("device B must still list exactly its own one app after A's revoke: %+v", after.Apps)
	}
	seqAfter, valsAfter, okAfter := after.mdApp(app.ID)
	if !okAfter || seqAfter != seqB {
		t.Fatalf("device B after A's revoke: app missing or wrong sequence (seq=%d ok=%v)", seqAfter, okAfter)
	}
	if fmt.Sprint(valsAfter["theme"]) != "dark" {
		t.Fatalf("device B config changed when A was revoked: %v", valsAfter)
	}
	if after.mdGrant(app.ID, "ai.chat") {
		t.Fatalf("device B must still not hold A's ai.chat grant after A is revoked: %+v", after.Grants)
	}
}
