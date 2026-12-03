package pairing

import (
	"net"
	"net/http"

	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/httpx"
)

// Routes exposes the enrollment endpoints (public) and the admin approval surface
// (scope devices).
func (s *Service) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: "POST", Pattern: "/enrollments", Auth: httpx.AuthNone, MaxBody: 16 << 10, Handler: s.handleCreate},
		{Method: "POST", Pattern: "/enrollments/poll", Auth: httpx.AuthNone, MaxBody: 16 << 10, Handler: s.handlePoll},
		{Method: "GET", Pattern: "/admin/enrollments", Auth: httpx.AuthAdmin, Scope: "devices", Handler: s.handleList},
		{Method: "POST", Pattern: "/admin/enrollments/approve-phrase", Auth: httpx.AuthAdmin, Scope: "devices", MaxBody: 1 << 10, Handler: s.handleApprovePhrase},
		{Method: "POST", Pattern: "/admin/enrollments/{id}/approve", Auth: httpx.AuthAdmin, Scope: "devices", Handler: s.handleApprove},
		{Method: "POST", Pattern: "/admin/enrollments/{id}/deny", Auth: httpx.AuthAdmin, Scope: "devices", Handler: s.handleDeny},
	}
}

// handleCreate: POST /enrollments (AuthNone, 16 KiB).
func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	var req CreateEnrollmentRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	res, err := s.CreateEnrollment(r.Context(), req, requestIP(r))
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, res)
}

// handlePoll: POST /enrollments/poll (AuthNone) with the DPoP proof header.
// Pending/slow_down are HTTP 400 with error code CONFLICT (428 has no mapping in
// the problem status table); approval returns the redeemed token pair.
func (s *Service) handlePoll(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		DeviceCode string `json:"deviceCode"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.DeviceCode == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "deviceCode is required")
	}
	proof := r.Header.Get("DPoP")
	outcome, err := s.Poll(r.Context(), body.DeviceCode, proof, r.Method, devices.RequestURL(r, s.TrustProxy))
	if err != nil {
		return err
	}
	switch outcome.State {
	case "approved":
		res := *outcome.Tokens
		res.DeviceID = outcome.Device
		return httpx.WriteJSON(w, http.StatusOK, res)
	case "authorization_pending", "slow_down":
		msg := "enrollment is pending approval"
		if outcome.State == "slow_down" {
			msg = "polling too fast; wait for the interval"
		}
		p := httpx.Errorf(httpx.CodeConflict, "%s", msg)
		p.Details = map[string]any{"state": outcome.State}
		// Task-specified: HTTP 400 with code CONFLICT (not the usual 409).
		return httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": p, "requestId": httpx.RequestID(r.Context())})
	default:
		return httpx.Errorf(httpx.CodeInternal, "unexpected poll outcome %q", outcome.State)
	}
}

// handleList: GET /admin/enrollments?state=pending (scope devices).
func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if _, err := adminActor(r); err != nil {
		return err
	}
	items, err := s.List(r.Context(), r.URL.Query().Get("state"))
	if err != nil {
		return err
	}
	if items == nil {
		items = []EnrollmentView{}
	}
	return httpx.WriteJSON(w, http.StatusOK, items)
}

// handleApprovePhrase: POST /admin/enrollments/approve-phrase (scope devices).
func (s *Service) handleApprovePhrase(w http.ResponseWriter, r *http.Request) error {
	actor, err := adminActor(r)
	if err != nil {
		return err
	}
	var body struct {
		Phrase string `json:"phrase"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.Phrase == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "phrase is required")
	}
	view, err := s.ApprovePhrase(r.Context(), body.Phrase, actor.ID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, view)
}

// handleApprove: POST /admin/enrollments/{id}/approve (scope devices).
func (s *Service) handleApprove(w http.ResponseWriter, r *http.Request) error {
	actor, err := adminActor(r)
	if err != nil {
		return err
	}
	view, err := s.Approve(r.Context(), r.PathValue("id"), actor.ID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, view)
}

// handleDeny: POST /admin/enrollments/{id}/deny (scope devices).
func (s *Service) handleDeny(w http.ResponseWriter, r *http.Request) error {
	actor, err := adminActor(r)
	if err != nil {
		return err
	}
	view, err := s.Deny(r.Context(), r.PathValue("id"), actor.ID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, view)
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

// requestIP extracts the client IP from RemoteAddr (host part).
func requestIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
