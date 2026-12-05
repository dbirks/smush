package snapshots

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
)

// MaxExtractBody is the response body cap for the generation file endpoint.
const MaxExtractBody = 4 << 20

// Routes returns the backup and generation-history endpoints (G-01, G-03, AC-16). Backups are
// admin-scope; reading generation sources is dev-scope.
func (s *Service) Routes() []httpx.Route {
	routes := []httpx.Route{
		{Method: http.MethodGet, Pattern: "/admin/backups/keys", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleBackupKeys},
		{Method: http.MethodPost, Pattern: "/admin/backups/rekey", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 4096, Handler: s.handleBackupRekey},
		{Method: http.MethodPost, Pattern: "/apps/{id}/backups", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 4096, Handler: s.handleCreate},
		{Method: http.MethodGet, Pattern: "/apps/{id}/backups", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleList},
		{Method: http.MethodPost, Pattern: "/backups/{id}/restore", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 1 << 20, Handler: s.handleRestore},
		{Method: http.MethodPost, Pattern: "/backups/{id}/restore-config", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 4096, Handler: s.handleRestoreConfig},
		{Method: http.MethodPost, Pattern: "/backups/{id}/pin", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 4096, Handler: s.handlePin},
		{Method: http.MethodPost, Pattern: "/apps/{id}/backups/prune", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 4096, Handler: s.handlePrune},
		{Method: http.MethodGet, Pattern: "/backups/{id}/config", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleConfig},
	}
	if s.gens != nil {
		routes = append(routes,
			httpx.Route{Method: http.MethodGet, Pattern: "/apps/{id}/generations/{a}/diff/{b}", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.handleDiff},
			httpx.Route{Method: http.MethodGet, Pattern: "/apps/{id}/generations/{gen}/files", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.handleGenerationFile},
		)
	}
	return routes
}

// appID reads and checks the {id} path parameter against the caller's app scope.
func appID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		httpx.WriteError(w, r, errInvalid("app id is required"))
		return "", false
	}
	actor := httpx.ActorFrom(r.Context())
	if !actor.AllowsApp(id) {
		httpx.WriteError(w, r, errForbidden("this token may not touch app %s", redactID(id)))
		return "", false
	}
	return id, true
}

type createRequest struct {
	Kind string `json:"kind"`
	// Encrypt explicitly requests encryption for a data backup. Backups are encrypted by default
	// (G-03); the opt-out is the explicit, audited Plaintext flag below.
	Encrypt bool `json:"encrypt,omitempty"`
	// Plaintext stores the data backup unencrypted: an explicit admin opt-out recorded in the
	// audit log, never the default (G-03, M4-003).
	Plaintext bool `json:"plaintext,omitempty"`
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	app, ok := appID(w, r)
	if !ok {
		return nil
	}
	var req createRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	by := actorLabel(r)
	var (
		snap *Snapshot
		err  error
	)
	switch strings.ToLower(strings.TrimSpace(req.Kind)) {
	case "", KindData:
		// Encrypted by default; plaintext only via the explicit, audited opt-out (M4-003).
		snap, err = s.CreateData(r.Context(), app, by, !req.Plaintext)
	case KindConfig:
		if req.Encrypt {
			return errInvalid("snapshots: configuration exports are never encrypted; they contain no secret material")
		}
		snap, err = s.CreateConfig(r.Context(), app, by)
	default:
		return errInvalid("snapshots: kind must be %q or %q", KindData, KindConfig)
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, snap)
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	app, ok := appID(w, r)
	if !ok {
		return nil
	}
	items, err := s.List(r.Context(), app)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[Snapshot]{Items: items, NextCursor: nil})
}

func (s *Service) handleConfig(w http.ResponseWriter, r *http.Request) error {
	id := strings.TrimSpace(r.PathValue("id"))
	// Load the snapshot first and enforce the actor's app scope against its app before touching
	// the payload (M4-001): a token restricted to app A must not read app B's export just because
	// it learned B's snapshot id.
	snap, err := s.Get(r.Context(), id)
	if err != nil {
		return err
	}
	actor := httpx.ActorFrom(r.Context())
	if !actor.AllowsApp(snap.AppID) {
		return errForbidden("this token may not touch app %s", redactID(snap.AppID))
	}
	export, err := s.ConfigExport(r.Context(), snap.ID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, export)
}

type restoreRequest struct {
	Keys    []string `json:"keys,omitempty"`
	DryRun  bool     `json:"dryRun,omitempty"`
	Confirm bool     `json:"confirm,omitempty"`
}

func (s *Service) handleRestore(w http.ResponseWriter, r *http.Request) error {
	id := strings.TrimSpace(r.PathValue("id"))
	var req restoreRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	snap, err := s.Get(r.Context(), id)
	if err != nil {
		return err
	}
	actor := httpx.ActorFrom(r.Context())
	if !actor.AllowsApp(snap.AppID) {
		return errForbidden("this token may not touch app %s", redactID(snap.AppID))
	}
	if req.DryRun {
		plan, err := s.PlanRestore(r.Context(), snap.ID, req.Keys)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, plan)
	}
	plan, err := s.Restore(r.Context(), snap.ID, req.Keys, req.Confirm, actorLabel(r))
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, plan)
}

type pinRequest struct {
	Pinned bool `json:"pinned"`
}

type configRestoreRequest struct {
	AllowOld bool `json:"allowOld,omitempty"`
	DryRun   bool `json:"dryRun,omitempty"`
	Confirm  bool `json:"confirm,omitempty"`
}

// handleRestoreConfig serves POST /backups/{id}/restore-config (M4-009): dry-run or confirmed
// restore of a configuration backup. App scope is enforced against the snapshot row, as for data
// restore and pin.
func (s *Service) handleRestoreConfig(w http.ResponseWriter, r *http.Request) error {
	id := strings.TrimSpace(r.PathValue("id"))
	var req configRestoreRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	snap, err := s.Get(r.Context(), id)
	if err != nil {
		return err
	}
	actor := httpx.ActorFrom(r.Context())
	if !actor.AllowsApp(snap.AppID) {
		return errForbidden("this token may not touch app %s", redactID(snap.AppID))
	}
	if req.DryRun {
		plan, err := s.PlanConfigRestore(r.Context(), snap.ID, req.AllowOld)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, plan)
	}
	plan, err := s.RestoreConfig(r.Context(), snap.ID, req.Confirm, actorLabel(r), req.AllowOld)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, plan)
}

func (s *Service) handlePin(w http.ResponseWriter, r *http.Request) error {
	id := strings.TrimSpace(r.PathValue("id"))
	var req pinRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	snap, err := s.Get(r.Context(), id)
	if err != nil {
		return err
	}
	actor := httpx.ActorFrom(r.Context())
	if !actor.AllowsApp(snap.AppID) {
		return errForbidden("this token may not touch app %s", redactID(snap.AppID))
	}
	if err := s.SetPinned(r.Context(), snap.ID, req.Pinned); err != nil {
		return err
	}
	// RR40-002: a pin decides what GC may delete, so it is an administrative change and its journal
	// write fails closed like every other one. This was the one new write whose error went to stderr
	// only (auditEvent), which answered 200 with the pin applied and nothing in the trail; the write
	// is one UPDATE, so there is no durability reason to keep that.
	if err := audit.Admin(r.Context(), s.db, s.now, "backup.pin", snap.ID, audit.OK, map[string]any{
		"appId": snap.AppID, "kind": snap.Kind, "pinned": req.Pinned,
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": snap.ID, "pinned": req.Pinned})
}

type pruneRequest struct {
	DryRun bool `json:"dryRun,omitempty"`
}

func (s *Service) handlePrune(w http.ResponseWriter, r *http.Request) error {
	app, ok := appID(w, r)
	if !ok {
		return nil
	}
	var req pruneRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	removed, err := s.Prune(r.Context(), app, req.DryRun)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"appId": app, "dryRun": req.DryRun, "removed": removed, "keep": s.keep,
	})
}

func (s *Service) handleDiff(w http.ResponseWriter, r *http.Request) error {
	app, ok := appID(w, r)
	if !ok {
		return nil
	}
	a, err := intParam(r, "a")
	if err != nil {
		return err
	}
	b, err := intParam(r, "b")
	if err != nil {
		return err
	}
	diffs, err := s.DiffGenerationArchives(r.Context(), app, a, b)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"appId": app, "from": a, "to": b, "changes": diffs,
	})
}

func (s *Service) handleGenerationFile(w http.ResponseWriter, r *http.Request) error {
	app, ok := appID(w, r)
	if !ok {
		return nil
	}
	gen, err := intParam(r, "gen")
	if err != nil {
		return err
	}
	want := r.URL.Query().Get("path")
	if strings.TrimSpace(want) == "" {
		return errInvalid("snapshots: ?path= is required")
	}
	content, err := s.GenerationFile(r.Context(), app, gen, want)
	if err != nil {
		return err
	}
	if int64(len(content)) > MaxExtractBody {
		return errQuota("snapshots: source file is %d bytes, limit %d", len(content), MaxExtractBody)
	}
	w.Header().Set("Content-Type", detectJSONOrText(content))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Smush-Content-Sha256", strings.TrimPrefix(objects.Hash(content), "sha256:"))
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(content)
	return err
}

func intParam(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, errInvalid("snapshots: %s must be a positive generation number", name)
	}
	return n, nil
}

// actorLabel records who asked for a backup.
func actorLabel(r *http.Request) string {
	actor := httpx.ActorFrom(r.Context())
	if actor.ID != "" {
		return actor.ID
	}
	return string(actor.Kind)
}

func detectJSONOrText(b []byte) string {
	var v any
	if err := json.Unmarshal(b, &v); err == nil {
		return "application/json; charset=utf-8"
	}
	return "text/plain; charset=utf-8"
}

// The keyring operations span all apps, so app-restricted tokens cannot use them.
func requireGlobalBackupAdmin(r *http.Request) error {
	if actor := httpx.ActorFrom(r.Context()); actor == nil || len(actor.AppIDs) != 0 {
		return errForbidden("an unrestricted admin token is required")
	}
	return nil
}

func (s *Service) handleBackupKeys(w http.ResponseWriter, r *http.Request) error {
	if err := requireGlobalBackupAdmin(r); err != nil {
		return err
	}
	active, counts, err := s.backupKeyCounts(r.Context())
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(counts))
	for id := range counts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		items = append(items, map[string]any{"keyId": id, "active": id == active, "dependentBackups": counts[id]})
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleBackupRekey(w http.ResponseWriter, r *http.Request) error {
	if err := requireGlobalBackupAdmin(r); err != nil {
		return err
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		return err
	}
	if !req.Confirm {
		active, err := s.currentKeyID(r.Context())
		if err != nil {
			return err
		}
		snaps, err := s.listAllSnapshots(r.Context())
		if err != nil {
			return err
		}
		pending := 0
		for _, snap := range snaps {
			if snap.Encrypted() && snap.KeyID() != active {
				pending++
			}
		}
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"dryRun": true, "activeKeyId": active, "checked": len(snaps), "rekeyed": 0, "wouldRekey": pending, "skipped": len(snaps) - pending})
	}
	result, err := s.RekeyBackups(r.Context())
	outcome := audit.OK
	if err != nil {
		outcome = audit.Error
	}
	// RR9-005: each backup commits on its own, so a part-way failure leaves real progress behind.
	// Report how far the run got. The context carries counts only, never key material.
	ectx := map[string]any{"actor": actorLabel(r)}
	for k, v := range result.progressContext() {
		ectx[k] = v
	}
	s.auditEvent(r.Context(), "backup.rekey-run", "backups", outcome, ectx)
	if err != nil {
		if result != nil && result.FailedBackupID != "" {
			s.auditEvent(r.Context(), "backup.rekey-failed", result.FailedBackupID, audit.Error, result.progressContext())
		}
		return rekeyProgressError(err, result)
	}
	return httpx.WriteJSON(w, http.StatusOK, result)
}

// progressContext returns the safe partial-progress fields of a rekey run for an audit event, or
// nil for a run that never started. The count is named "reencrypted" rather than "rekeyed"
// because the audit redactor hides every value under a key matching "key", and the failed backup
// id travels as an event target because a bare UUID is redacted as a credential-shaped blob.
func (r *RekeyResult) progressContext() map[string]any {
	if r == nil {
		return nil
	}
	return map[string]any{
		"checked":     r.Checked,
		"reencrypted": r.Rekeyed,
		"skipped":     r.Skipped,
		"resumable":   true,
	}
}

// rekeyProgressError attaches partial progress to a failed rekey response so an operator can see
// how far the resumable pass got. Problem errors keep their code and message and gain progress
// details (counts plus the failed backup id, never key material); any other error is returned
// unchanged so httpx renders its generic internal body instead of the underlying text.
func rekeyProgressError(err error, res *RekeyResult) error {
	var p *httpx.Problem
	if !errors.As(err, &p) {
		return err
	}
	details := map[string]any{}
	for k, v := range p.Details {
		details[k] = v
	}
	if res != nil {
		details["activeKeyId"] = res.ActiveKeyID
		details["checked"] = res.Checked
		details["rekeyed"] = res.Rekeyed
		details["skipped"] = res.Skipped
		details["resumable"] = true
		if res.FailedBackupID != "" {
			details["failedBackupId"] = res.FailedBackupID
		}
	}
	return &httpx.Problem{Code: p.Code, Message: p.Message, Retryable: p.Retryable, Details: details}
}
