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

// TokenPairResponse is the body of POST /auth/refresh: the rotated key-bound pair.
// It is exported (a pure rename of the former package-private tokenPairResponse, no
// behaviour change) so internal/api can reflect over it and pin its field set against the
// TokenPair schema in api/openapi.json — an unexported literal there could drift from the
// spec in either direction with every gate green.
type TokenPairResponse struct {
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
//
// Order matters (M3-001): the per-IP rate limit runs first, then the token is
// format-checked, then the proof is verified WITHOUT admitting its jti, and only
// then are the token's existence and its binding to the proof key checked
// (read-only). The jti is admitted to the replay store only after all of that,
// so an unauthenticated caller with bogus tokens writes nothing; the store
// itself is bounded and fails closed (UNAVAILABLE) when full.
func (s *Service) handleRefresh(w http.ResponseWriter, r *http.Request) error {
	now := s.now().UTC()
	// Per-client-IP sliding-window limit on unauthenticated attempts (M3-001).
	if !s.refreshLimit.Allow(requestClientIP(r), now) {
		return httpx.Errorf(httpx.CodeQuota, "too many refresh attempts, slow down")
	}
	var body struct {
		RefreshToken string `json:"refreshToken"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.RefreshToken == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "refreshToken is required")
	}
	hash, err := validateTokenFormat(body.RefreshToken, RefreshPrefix)
	if err != nil {
		return err
	}
	// Verify the proof without admitting its jti (no replay-store write yet).
	thumbprint, jti, err := verifyProofCore(now, s.IatSkew, nil, false, r.Header.Get("DPoP"), r.Method,
		RequestURL(r, s.TrustProxy), "")
	if err != nil {
		return err
	}
	// Authenticate the refresh token and its key binding (read-only).
	if err := s.checkRefreshToken(r.Context(), hash, thumbprint); err != nil {
		return err
	}
	// Only now is the jti admitted to the replay store (bounded, fail-closed).
	if err := admitJTI(r.Context(), s.db, now, jti, jtiStoreCap); err != nil {
		return err
	}
	access, refresh, err := s.RotateRefresh(r.Context(), thumbprint, body.RefreshToken)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, TokenPairResponse{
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
