package api

import (
	"net/http"
	"path/filepath"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/doctor"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
	"github.com/dbirks/smush/internal/version"
	"github.com/dbirks/smush/internal/web"
)

func (s *Server) ownRoutes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Pattern: "/healthz", Auth: httpx.AuthNone, Root: true, Handler: s.handleHealthz},
		{Method: http.MethodGet, Pattern: "/readyz", Auth: httpx.AuthNone, Root: true, Handler: s.handleReadyz},
		{Method: http.MethodGet, Pattern: "/info", Auth: httpx.AuthNone, Handler: s.handleInfo},
		{Method: http.MethodGet, Pattern: "/doctor", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleDoctor},
		{Method: http.MethodPost, Pattern: "/auth/bootstrap", Auth: httpx.AuthNone, MaxBody: 8192, Handler: s.handleBootstrap},
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) error {
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) error {
	if err := s.db.PingContext(r.Context()); err != nil {
		return httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "reason": "database unavailable"})
	}
	migs, err := store.Migrations()
	if err != nil {
		return httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "reason": "migrations unavailable"})
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT version FROM schema_migrations`)
	if err != nil {
		return httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "reason": "migrations check failed"})
	}
	defer rows.Close()

	applied := make(map[string]bool)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "reason": "migrations scan failed"})
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "reason": "migrations check failed"})
	}
	for _, m := range migs {
		if !applied[m.Version] {
			return httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "reason": "pending migrations"})
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) error {
	verStr, _ := s.ver["version"].(string)
	if verStr == "" {
		verStr = version.Version
	}
	proto := s.ver["protocolVersion"]
	if proto == nil {
		proto = store.ProtocolVersion
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"serverId":        s.serverID,
		"protocolVersion": proto,
		"version":         verStr,
		"tls":             s.cfg.TLSCert != "",
		"previewOrigin":   s.PreviewOrigin(),
	})
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) error {
	home := ""
	if filepath.Base(s.paths.Data) == "data" && filepath.Dir(s.paths.Data) == filepath.Dir(s.paths.Config) {
		home = filepath.Dir(s.paths.Data)
	}
	checks := doctor.Run(r.Context(), doctor.Options{
		Home:   home,
		Server: originForListen(s.ListenAddr(), s.cfg.PublicURL, s.scheme()),
		Assets: web.HasDistAssets,
	})
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"checks": checks})
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) error {
	if !auth.IsLoopback(auth.ClientIP(r)) {
		return httpx.Errorf(httpx.CodeForbidden, "bootstrap token redemption is only allowed from loopback")
	}
	var body struct {
		Token string `json:"token"`
		Label string `json:"label"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	label := body.Label
	if label == "" {
		label = "CLI"
	}
	tok, err := s.auth.RedeemBootstrap(r.Context(), body.Token, label)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"token": tok})
}
