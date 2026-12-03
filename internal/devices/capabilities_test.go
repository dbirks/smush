package devices

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/testutil"
)

func TestCapabilitiesRoute(t *testing.T) {
	svc := New(testutil.DB(t), testutil.NewClock().Now)
	id, _, _ := seedDevice(t, svc, testKey(t))
	path := "/api/v1/devices/" + id + "/capabilities"
	for _, tc := range []struct {
		name   string
		actor  *httpx.Actor
		path   string
		status int
		code   string
	}{
		{"anonymous", nil, path, http.StatusUnauthorized, httpx.CodeUnauthenticated},
		{"wrong scope", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}}, path, http.StatusForbidden, httpx.CodeForbidden},
		{"unknown", testAdminActor(t), "/api/v1/devices/missing/capabilities", http.StatusNotFound, httpx.CodeNotFound},
		{"success", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"devices"}}, path, http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, svc, tc.actor)
			status, raw, code := doJSON(t, "GET", srv.URL+tc.path, nil, nil)
			if status != tc.status || code != tc.code {
				t.Fatalf("status=%d code=%s body=%s", status, code, raw)
			}
			if status != http.StatusOK {
				return
			}
			var got struct {
				DeviceID     string `json:"deviceId"`
				Platform     string `json:"platform"`
				Source       string `json:"source"`
				Capabilities []struct {
					ID string `json:"id"`
				} `json:"capabilities"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			registry, err := permissions.LoadEmbedded()
			if err != nil {
				t.Fatal(err)
			}
			expected := registry.Catalog("watchos")
			if got.DeviceID != id || got.Platform != "watchos" || got.Source != "registry" || len(got.Capabilities) == 0 || len(got.Capabilities) != len(expected) {
				t.Fatalf("unexpected response: %s", raw)
			}
			for i, cap := range got.Capabilities {
				if cap.ID != expected[i]["id"] {
					t.Fatalf("unexpected capability: %s", cap.ID)
				}
			}
		})
	}
}
