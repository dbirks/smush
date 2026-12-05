package releases

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// DeployRoutes returns the deployment and generation endpoints of this package
// (API-01). d carries the deployment surface; gens and objs are needed for the
// generation list/show/upload routes, so the whole group is taken together.
func DeployRoutes(d *Deployer, gens *Store, objs ObjectSource) []httpx.Route {
	if refs, ok := objs.(interface {
		Ref(context.Context, *sql.Tx, string) error
	}); ok {
		gens.SetObjects(refs)
	}
	d.objects = objs
	h := &deployHandler{deployer: d, gens: gens, objs: objs}
	return []httpx.Route{
		{Method: "POST", Pattern: "/apps/{id}/deployments", Auth: httpx.AuthAdmin, Scope: "deploy",
			MaxBody: 16 << 10, Handler: h.handleDeploy},
		{Method: "GET", Pattern: "/apps/{id}/deployments", Auth: httpx.AuthAdmin, Scope: "deploy",
			Handler: h.handleDeploymentList},
		{Method: "POST", Pattern: "/apps/{id}/generations", Auth: httpx.AuthAdmin, Scope: "deploy",
			MaxBody: 64 << 20, Handler: h.handleGenerationUpload},
		{Method: "GET", Pattern: "/apps/{id}/generations", Auth: httpx.AuthAdmin, Scope: "dev",
			Handler: h.handleGenerationList},
		{Method: "GET", Pattern: "/apps/{id}/generations/{gen}", Auth: httpx.AuthAdmin, Scope: "dev",
			Handler: h.handleGenerationGet},
		{Method: "POST", Pattern: "/apps/{id}/generations/{gen}/pin", Auth: httpx.AuthAdmin, Scope: "dev",
			MaxBody: 4 << 10, Handler: h.handleGenerationPin},
	}
}

type deployHandler struct {
	deployer *Deployer
	gens     *Store
	objs     ObjectSource
}

// DeploymentCreateRequest is the JSON body of POST /apps/{id}/deployments: the Go counterpart of the
// `DeploymentCreateRequest` schema in api/openapi.json. It is exported, and named, so that
// internal/api can reflect over it and pin the two field sets against each other (RR38-005) — an
// anonymous struct here could drift from the spec in either direction with every gate staying green,
// which is the class of defect RR36-001 was about.
type DeploymentCreateRequest struct {
	DeviceID         string `json:"deviceId"`
	Generation       int64  `json:"generation"`
	Rollback         bool   `json:"rollback"`
	Confirm          bool   `json:"confirm"`
	ApproveMigration bool   `json:"approveMigration"`
}

// handleDeploy: POST /apps/{id}/deployments
// {"deviceId":…,"generation":N,"rollback":true,"confirm":true,"approveMigration":false}.
// A rollback is a destructive-feeling action (it re-publishes older code), so the
// API requires an explicit confirm flag (G-01, CLI-01).
func (h *deployHandler) handleDeploy(w http.ResponseWriter, r *http.Request) error {
	if _, err := deployActor(r); err != nil {
		return err
	}
	var body DeploymentCreateRequest
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.DeviceID == "" {
		return invalid("deviceId", "deviceId is required")
	}
	if body.Generation < 1 {
		return invalid("generation", "generation must be 1 or greater")
	}
	if body.Rollback && !body.Confirm {
		return invalid("confirm", "a rollback re-publishes older code; send {\"confirm\":true}")
	}
	actor := httpx.ActorFrom(r.Context())
	dep, err := h.deployer.Deploy(r.Context(), body.DeviceID, r.PathValue("id"), body.Generation,
		deployerLabel(actor), body.Rollback, body.ApproveMigration)
	if err != nil {
		// A storage-schema downgrade that needs approval answers CONFLICT with
		// details.reason == "migration_approval_required"; httpx.Status already maps CONFLICT to the
		// 409 this contract documents (G-02), so the problem is returned as the handler built it
		// instead of being re-rendered under a bespoke code (RR35-001).
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, dep)
}

// handleDeploymentList: GET /apps/{id}/deployments?deviceId=&limit=.
func (h *deployHandler) handleDeploymentList(w http.ResponseWriter, r *http.Request) error {
	if _, err := deployActor(r); err != nil {
		return err
	}
	items, err := h.deployer.History(r.Context(), r.PathValue("id"), r.URL.Query().Get("deviceId"), httpx.Limit(r))
	if err != nil {
		return err
	}
	if items == nil {
		items = []Deployment{}
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[Deployment]{Items: items})
}

// handleGenerationList: GET /apps/{id}/generations (scope dev, newest first).
func (h *deployHandler) handleGenerationList(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	app, err := lookupApp(r.Context(), h.deployer.db, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, err := h.gens.List(r.Context(), app.uuid)
	if err != nil {
		return err
	}
	items := make([]GenerationView, 0, len(list))
	for _, g := range list {
		items = append(items, viewOf(&g))
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[GenerationView]{Items: items})
}

// handleGenerationGet: GET /apps/{id}/generations/{gen} — the stored manifest plus
// its detached signature, so an admin can re-verify a generation offline.
func (h *deployHandler) handleGenerationGet(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	g, err := h.generationFor(r)
	if err != nil {
		return err
	}
	var manifest json.RawMessage = json.RawMessage(g.ManifestJSON)
	out := map[string]any{
		"appUuid":      g.AppID,
		"manifest":     manifest,
		"signature":    g.Signature,
		"keyId":        g.KeyID,
		"alg":          g.Signed().Alg,
		"generation":   viewOf(g),
		"signedRecord": g.Signed(),
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// handleGenerationPin: POST /apps/{id}/generations/{gen}/pin {"pinned":true}.
// Pinned generations survive garbage collection (G-03).
func (h *deployHandler) handleGenerationPin(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	var body struct {
		Pinned *bool `json:"pinned"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.Pinned == nil {
		return invalid("pinned", "body must be {\"pinned\":true|false}")
	}
	g, err := h.generationFor(r)
	if err != nil {
		return err
	}
	if err := h.gens.SetPinned(r.Context(), g.AppID, g.Generation, *body.Pinned); err != nil {
		return err
	}
	// G-03: pinning keeps a generation alive through garbage collection, which is an
	// administrative change to the release history.
	if e := audit.Admin(r.Context(), h.deployer.db, h.deployer.now, "release.pin", g.AppID, audit.OK, map[string]any{
		"generation": g.Generation, "pinned": *body.Pinned,
	}); e != nil {
		return e
	}
	updated, err := h.gens.Get(r.Context(), g.AppID, g.Generation)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, viewOf(updated))
}

func (h *deployHandler) generationFor(r *http.Request) (*Generation, error) {
	app, err := lookupApp(r.Context(), h.deployer.db, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	gen, err := parseGenerationArg(r.PathValue("gen"))
	if err != nil {
		return nil, err
	}
	return h.gens.Get(r.Context(), app.uuid, gen)
}

// GenerationView is the wire form of a Generation row: the canonical manifest text
// is a blob and is only returned by the single-generation endpoint. Exported as a pure rename
// of the former package-private generationView, no behaviour change, so internal/api can pin
// its JSON tags against the Generation schema in api/openapi.json.
type GenerationView struct {
	Generation       int64     `json:"generation"`
	ParentGeneration *int64    `json:"parentGeneration"`
	ManifestHash     string    `json:"manifestHash"`
	Signature        string    `json:"signature"`
	KeyID            string    `json:"keyId"`
	Pinned           bool      `json:"pinned"`
	BundleObject     string    `json:"bundleObject"`
	BackendObject    string    `json:"backendObject,omitempty"`
	SourceObject     string    `json:"sourceObject,omitempty"`
	CreatedBy        string    `json:"createdBy"`
	CreatedAt        time.Time `json:"createdAt"`
}

func viewOf(g *Generation) GenerationView {
	return GenerationView{
		Generation: g.Generation, ParentGeneration: g.Parent, ManifestHash: g.ManifestHash,
		Signature: g.Signature, KeyID: g.KeyID, Pinned: g.Pinned,
		BundleObject: g.BundleObject, BackendObject: g.BackendObject, SourceObject: g.SourceObject,
		CreatedBy: g.CreatedBy, CreatedAt: g.CreatedAt,
	}
}

func parseGenerationArg(s string) (int64, error) {
	var n int64
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil || n < 1 || fmt.Sprintf("%d", n) != strings.TrimSpace(s) {
		return 0, invalid("generation", "generation must be a positive integer, got %q", redactShort(s))
	}
	return n, nil
}

// deployActor and devActor duplicate the api middleware's scope checks so these
// handlers fail closed even when mounted without the wrapper.
func deployActor(r *http.Request) (*httpx.Actor, error) {
	a := httpx.ActorFrom(r.Context())
	if a.Kind != httpx.ActorAdmin {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "admin authentication required")
	}
	if !a.HasScope("deploy") {
		return nil, httpx.Errorf(httpx.CodeForbidden, "missing deploy scope")
	}
	return a, nil
}

func devActor(r *http.Request) (*httpx.Actor, error) {
	a := httpx.ActorFrom(r.Context())
	if a.Kind != httpx.ActorAdmin {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "admin authentication required")
	}
	if !a.HasScope("dev") {
		return nil, httpx.Errorf(httpx.CodeForbidden, "missing dev scope")
	}
	return a, nil
}

// deployerLabel records who asked for a deployment in deployments.created_by.
func deployerLabel(a *httpx.Actor) string {
	if a == nil || a.ID == "" {
		return "admin"
	}
	return a.ID
}

// manifestDraft is the client-supplied half of a release manifest. The server owns
// everything content- or clock-derived: appUuid, generation, parentGeneration,
// createdAt and every object hash/size come from the uploaded parts (B-03, G-01).
type manifestDraft struct {
	AppID                 string          `json:"appId"`
	DisplayName           string          `json:"displayName,omitempty"`
	RuntimeRange          string          `json:"runtimeRange"`
	SDKVersion            string          `json:"sdkVersion"`
	Targets               []string        `json:"targets"`
	EntryKind             string          `json:"entryKind"`
	RequestedCapabilities []string        `json:"requestedCapabilities,omitempty"`
	StorageSchemaVersion  int             `json:"storageSchemaVersion"`
	ConfigSchema          json.RawMessage `json:"configSchema,omitempty"`
	Backend               *struct {
		Kind  string       `json:"kind"`
		Image string       `json:"image,omitempty"`
		Jobs  []BackendJob `json:"jobs,omitempty"`
	} `json:"backend,omitempty"`
}

// draftBackendJobType is the J-01 job-kind pattern (protocol/schemas/manifest.v1.json
// backend.jobs[].items.properties.type.pattern).
var draftBackendJobType = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// validateDraftBackendJobs enforces the J-01 declaration rules on the
// client-supplied draft.backend.jobs: pattern, at most 32, no duplicates.
func validateDraftBackendJobs(jobs []BackendJob) error {
	if len(jobs) == 0 {
		return nil
	}
	if len(jobs) > 32 {
		return invalid("backend.jobs", "at most 32 job kinds may be declared in backend.jobs, got %d", len(jobs))
	}
	seen := make(map[string]int, len(jobs))
	for i, j := range jobs {
		field := fmt.Sprintf("backend.jobs[%d].type", i)
		if !draftBackendJobType.MatchString(j.Type) {
			return invalid(field, "backend.jobs[%d].type %q must match %s", i, j.Type, `^[a-z][a-z0-9_.-]{0,63}$`)
		}
		if first, dup := seen[j.Type]; dup {
			return invalid(field, "backend.jobs[%d].type %q duplicates backend.jobs[%d].type", i, j.Type, first)
		}
		seen[j.Type] = i
	}
	return nil
}

// Multipart field names POST /apps/{id}/generations accepts.
const (
	fieldDraft   = "manifestDraft"
	fieldBundle  = "bundle"
	fieldAsset   = "asset"
	fieldBackend = "backend"
	fieldSource  = "source"
)

// uploadDraftMax bounds the manifestDraft JSON field.
const uploadDraftMax int64 = 256 << 10

// handleGenerationUpload: POST /apps/{id}/generations, multipart/form-data:
//
//	manifestDraft  text field, required, JSON manifest draft
//	bundle         file field, required, the app entry bundle
//	asset          file field, repeatable; the part filename is the asset path
//	backend        file field, optional wasm-js backend bundle
//	source         file field, optional source archive (tar) for `smush extract`
//
// Every file is stored in the object store as it streams in, then one immutable,
// signed generation is created referencing those hashes. Route.MaxBody bounds the
// whole upload; an object larger than the store limit fails with QUOTA.
func (h *deployHandler) handleGenerationUpload(w http.ResponseWriter, r *http.Request) error {
	actor, err := deployActor(r)
	if err != nil {
		return err
	}
	app, err := lookupApp(r.Context(), h.deployer.db, r.PathValue("id"))
	if err != nil {
		return err
	}
	if app.status != "active" {
		return httpx.Errorf(httpx.CodeConflict, "app %s is archived and cannot take new generations", app.key)
	}
	if h.objs == nil {
		return httpx.Errorf(httpx.CodeUnavailable, "no object store is configured")
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "expected multipart/form-data: %v", err)
	}

	var (
		draft         *manifestDraft
		assets        []Asset
		entryHash     string
		entryBytes    int64
		backendHash   string
		sourceHash    string
		seenAssetPath = map[string]bool{}
	)

	for {
		part, perr := reader.NextPart()
		if errors.Is(perr, io.EOF) {
			break
		}
		if perr != nil {
			return httpx.Errorf(httpx.CodeInvalidArgument, "multipart body: %v", perr)
		}
		field := part.FormName()
		switch field {
		case fieldDraft:
			if draft != nil {
				_ = part.Close()
				return invalid(fieldDraft, "only one manifestDraft part is allowed")
			}
			raw, rerr := io.ReadAll(io.LimitReader(part, uploadDraftMax+1))
			_ = part.Close()
			if rerr != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "manifestDraft: %v", rerr)
			}
			if int64(len(raw)) > uploadDraftMax {
				return httpx.Errorf(httpx.CodeQuota, "manifestDraft is larger than %d bytes", uploadDraftMax)
			}
			var d manifestDraft
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&d); err != nil {
				return invalid(fieldDraft, "manifestDraft: %v", err)
			}
			draft = &d
		case fieldBundle, fieldAsset, fieldBackend, fieldSource:
			assetPath := ""
			if field == fieldAsset {
				// The part filename carries the project-relative asset path and may
				// contain '/'; absolute paths and traversal are rejected here, the shape
				// later by ValidateManifest.
				assetPath = filepath.ToSlash(strings.TrimPrefix(part.FileName(), "./"))
				if assetPath == "" || strings.HasPrefix(assetPath, "/") || strings.Contains(assetPath, "../") {
					_ = part.Close()
					return invalid(fieldAsset, "asset %q must be a project-relative path", redactShort(part.FileName()))
				}
				if seenAssetPath[assetPath] {
					_ = part.Close()
					return httpx.Errorf(httpx.CodeConflict, "asset path %q was uploaded twice", redactShort(assetPath))
				}
				seenAssetPath[assetPath] = true
			}
			hash, size, perr := h.objs.Put(r.Context(), part, objectMediaType(field))
			_ = part.Close() // the part is closed whether or not the store took it
			if perr != nil {
				return perr
			}
			switch field {
			case fieldBundle:
				if entryHash != "" {
					return httpx.Errorf(httpx.CodeConflict, "only one bundle part is allowed")
				}
				entryHash, entryBytes = hash, size
			case fieldAsset:
				assets = append(assets, Asset{Path: assetPath, Hash: hash, Bytes: size})
			case fieldBackend:
				if backendHash != "" {
					return httpx.Errorf(httpx.CodeConflict, "only one backend part is allowed")
				}
				backendHash = hash
			case fieldSource:
				if sourceHash != "" {
					return httpx.Errorf(httpx.CodeConflict, "only one source part is allowed")
				}
				sourceHash = hash
			}
		default:
			_ = part.Close()
			return invalid(fieldDraft, "unexpected multipart field %q", redactShort(field))
		}
	}

	if draft == nil {
		return invalid(fieldDraft, "a manifestDraft part is required")
	}
	if draft.Backend != nil {
		// The declaration arrives from the client, so re-check it before it is
		// copied into the signed manifest (J-01, ARCHITECTURE §12).
		if err := validateDraftBackendJobs(draft.Backend.Jobs); err != nil {
			return err
		}
	}
	if entryHash == "" {
		return invalid(fieldBundle, "a bundle part is required")
	}
	if draft.AppID != "" && draft.AppID != app.key {
		return invalid("appId", "manifestDraft appId %q does not match app %q", redactShort(draft.AppID), app.key)
	}

	m := &Manifest{
		SchemaVersion:         SchemaVersion,
		AppID:                 app.key,
		AppUUID:               app.uuid,
		DisplayName:           firstNonEmpty(draft.DisplayName, app.name),
		RuntimeRange:          draft.RuntimeRange,
		SDKVersion:            draft.SDKVersion,
		UIProtocolVersion:     UIProtocolVersion,
		Targets:               draft.Targets,
		EntryKind:             draft.EntryKind,
		EntryObject:           entryHash,
		EntryBytes:            entryBytes,
		Assets:                assets,
		RequestedCapabilities: draft.RequestedCapabilities,
		StorageSchemaVersion:  draft.StorageSchemaVersion,
		ConfigSchema:          draft.ConfigSchema,
		SourceObject:          sourceHash,
		CreatedAt:             "", // Store.Create stamps the clock-derived fields
	}
	if m.Assets == nil {
		m.Assets = []Asset{}
	}
	if m.RequestedCapabilities == nil {
		m.RequestedCapabilities = []string{}
	}
	if draft.Backend != nil && (backendHash != "" || draft.Backend.Image != "") {
		kind := draft.Backend.Kind
		if kind == "" {
			kind = "wasm-js"
		}
		m.Backend = &Backend{Kind: kind, Object: backendHash, Image: draft.Backend.Image, Jobs: draft.Backend.Jobs}
	}

	// Validation and signing happen inside Store.Create; objects stored by a create
	// that then fails stay unreferenced and are reclaimed by the object GC.
	created, err := h.gens.Create(r.Context(), app.uuid, m, deployerLabel(actor))
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, viewOf(created))
}

func objectMediaType(field string) string {
	switch field {
	case fieldSource:
		return "application/x-tar"
	case fieldAsset, fieldBackend:
		return "application/octet-stream"
	default:
		return "application/javascript"
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
