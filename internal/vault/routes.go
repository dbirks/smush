package vault

import (
	"encoding/base64"
	"net/http"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// Routes returns the vault control-plane endpoints (SEC-01). Scope: vault (or the admin superscope).
//
// There is deliberately NO route that returns a secret value: the API exposes metadata, creates
// versions and revokes them; plaintext is only ever read in-process by the broker and backends.
func (v *Vault) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Pattern: "/admin/secrets", Auth: httpx.AuthAdmin, Scope: "vault", Handler: v.handleList},
		{Method: http.MethodPost, Pattern: "/admin/secrets", Auth: httpx.AuthAdmin, Scope: "vault", MaxBody: 70 << 10, Handler: v.handleSet},
		{Method: http.MethodPost, Pattern: "/admin/secrets/{name}/revoke", Auth: httpx.AuthAdmin, Scope: "vault", MaxBody: 4096, Handler: v.handleRevoke},
	}
}

// setRequest carries the name and the value. Value is base64 when Encoding is "base64" (default
// "text"); the CLI reads the value from stdin or a protected file so it never lands in shell args.
type setRequest struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Encoding string `json:"encoding,omitempty"`
}

func (v *Vault) handleList(w http.ResponseWriter, r *http.Request) error {
	items, err := v.List(r.Context())
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[SecretMeta]{Items: items, NextCursor: nil})
}

func (v *Vault) handleSet(w http.ResponseWriter, r *http.Request) error {
	var req setRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	value := []byte(req.Value)
	if req.Encoding == "base64" {
		b, err := base64.StdEncoding.DecodeString(req.Value)
		if err != nil {
			return httpx.Errorf(httpx.CodeInvalidArgument, "value is not valid base64")
		}
		value = b
	} else if req.Encoding != "" && req.Encoding != "text" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "unknown encoding %q (use \"text\" or \"base64\")", req.Encoding)
	}
	version, err := v.Set(r.Context(), req.Name, value)
	if err != nil {
		return err
	}
	// SEC-01: the trail records that a version of a named secret was created, never its value.
	// `secretName` is not a secret word for the redactor, so the name survives; a value under any
	// key naming a secret would be blanked by audit.Redact anyway, and none is sent here.
	if err := audit.Admin(r.Context(), v.db, v.now, "secret.set", req.Name, audit.OK, map[string]any{
		"name": req.Name, "version": version, "encoding": req.Encoding,
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"name": req.Name, "version": version})
}

func (v *Vault) handleRevoke(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if err := v.Revoke(r.Context(), name); err != nil {
		return err
	}
	if err := audit.Admin(r.Context(), v.db, v.now, "secret.revoke", name, audit.OK, map[string]any{"name": name}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"name": name, "revoked": true})
}
