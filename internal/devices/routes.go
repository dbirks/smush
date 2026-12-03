package devices

import (
	"net/http"

	"github.com/dbirks/smush/internal/httpx"
)

// Routes exposes the device admin surface and the token refresh endpoint
// (docs/ARCHITECTURE.md §4). /device/sync and /device/ack are a later task.
func (s *Service) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: "GET", Pattern: "/devices", Auth: httpx.AuthAdmin, Scope: "devices", Handler: s.handleList},
		{Method: "GET", Pattern: "/devices/{id}/capabilities", Auth: httpx.AuthAdmin, Scope: "devices", Handler: s.handleCapabilities},
		{Method: "GET", Pattern: "/devices/{id}", Auth: httpx.AuthAdmin, Scope: "devices", Handler: s.handleGet},
		{Method: "POST", Pattern: "/devices/{id}/revoke", Auth: httpx.AuthAdmin, Scope: "devices", MaxBody: 1024, Handler: s.handleRevoke},
		{Method: "POST", Pattern: "/auth/refresh", Auth: httpx.AuthNone, MaxBody: 1 << 10, Handler: s.handleRefresh},
	}
}

type tokenPairResponse struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	TokenType    string `json:"tokenType"`
	ExpiresIn    int    `json:"expiresIn"`
}

// handleList: GET /devices (scope devices).
func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	actor, err := adminActor(r)
	if err != nil {
		return err
	}
	_ = actor
	devices, err := s.List(r.Context())
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[Device]{Items: devices})
}

// handleGet: GET /devices/{id} (scope devices).
func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if _, err := adminActor(r); err != nil {
		return err
	}
	d, err := s.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, d)
}

// handleRevoke: POST /devices/{id}/revoke (scope devices), body {"confirm":true}.
func (s *Service) handleRevoke(w http.ResponseWriter, r *http.Request) error {
	if _, err := adminActor(r); err != nil {
		return err
	}
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if !body.Confirm {
		return httpx.Errorf(httpx.CodeInvalidArgument, "body must be {\"confirm\":true}")
	}
	if err := s.Revoke(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": r.PathValue("id"), "status": "revoked"})
}

// handleRefresh: POST /auth/refresh (AuthNone + DPoP proof, no ath). Rotates the
// refresh token and returns a fresh key-bound pair.
func (s *Service) handleRefresh(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		RefreshToken string `json:"refreshToken"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.RefreshToken == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "refreshToken is required")
	}
	proof := r.Header.Get("DPoP")
	thumbprint, err := verifyProof(r.Context(), s.db, s.now().UTC(), s.IatSkew, proof, r.Method, RequestURL(r, s.TrustProxy), "")
	if err != nil {
		return err
	}
	access, refresh, err := s.RotateRefresh(r.Context(), thumbprint, body.RefreshToken)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, tokenPairResponse{
		AccessToken:  access,
		RefreshToken: refresh,
		TokenType:    "DPoP",
		ExpiresIn:    tokenExpirySeconds,
	})
}

// adminActor resolves and checks the admin actor (defense in depth: the api
// middleware also enforces Route.Auth/Scope).
func adminActor(r *http.Request) (*httpx.Actor, error) {
	a := httpx.ActorFrom(r.Context())
	if a.Kind != httpx.ActorAdmin {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "admin authentication required")
	}
	if !a.HasScope("devices") {
		return nil, httpx.Errorf(httpx.CodeForbidden, "missing devices scope")
	}
	return a, nil
}
