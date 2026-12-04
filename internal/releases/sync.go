package releases

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// ProtocolVersion is the wire protocol this server speaks (API-01).
const ProtocolVersion = 1

// ObjectSource is the content-addressed object store: /device/sync reports object
// sizes through it and GET /objects/{hash} streams through it. *objects.Store
// satisfies it; keeping the interface here avoids a releases → objects import.
type ObjectSource interface {
	Open(ctx context.Context, hash string) (io.ReadCloser, int64, error)
	Put(ctx context.Context, r io.Reader, mediaType string) (string, int64, error)
}

// ConfigSource computes the effective per-install configuration for a device
// (*appconfig.Service satisfies it; keeping the interface here avoids a
// releases → appconfig import).
type ConfigSource interface {
	Effective(ctx context.Context, app string, device *string, schema json.RawMessage) (map[string]any, map[string]string, int, error)
}

// SyncExtender may add fields to a /device/sync response — internal/permissions
// uses it to fill "grants" (P-01). Extenders run in registration order over the
// assembled response map; an extender error aborts the sync.
type SyncExtender func(ctx context.Context, deviceID string, resp map[string]any) error

// SyncHandler serves the device-facing surface: the sync payload, deployment
// acknowledgements and object downloads.
type SyncHandler struct {
	db       *sql.DB
	gens     *Store
	signer   *Signer
	deployer *Deployer
	objs     ObjectSource
	configs  ConfigSource
	now      func() time.Time
	log      *slog.Logger

	// ServerID returns this instance's id from the servers table; the api wiring
	// points it at the value store.EnsureServer returned.
	ServerID func(ctx context.Context) (string, error)

	extenders []SyncExtender
}

// NewSync returns a device-facing handler. objs may not be nil; signer provides
// the trust root devices pin (A-03).
func NewSync(db *sql.DB, gens *Store, signer *Signer, deployer *Deployer, objs ObjectSource, now func() time.Time) *SyncHandler {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	s := &SyncHandler{db: db, gens: gens, signer: signer, deployer: deployer, objs: objs, now: now, log: slog.Default()}
	s.ServerID = s.serverID
	return s
}

// Log replaces the handler's logger.
func (s *SyncHandler) Log(l *slog.Logger) {
	if l != nil {
		s.log = l
	}
}

// SetConfig attaches the per-install configuration service used to populate
// apps[].config in /device/sync (CFG-01, AC-28).
func (s *SyncHandler) SetConfig(c ConfigSource) {
	s.configs = c
}

// UseExtender registers a SyncExtender (internal/permissions calls this at wiring
// time so it can publish grants without editing this package).
func (s *SyncHandler) UseExtender(f SyncExtender) {
	if f != nil {
		s.extenders = append(s.extenders, f)
	}
}

// SyncRoutes returns /device/sync, /device/ack and /objects/{hash}.
func SyncRoutes(s *SyncHandler) []httpx.Route {
	return []httpx.Route{
		{Method: "GET", Pattern: "/device/sync", Auth: httpx.AuthDevice, Handler: s.handleSync},
		{Method: "POST", Pattern: "/device/ack", Auth: httpx.AuthDevice, MaxBody: 16 << 10, Handler: s.handleAck},
		{Method: "GET", Pattern: "/objects/{hash}", Auth: httpx.AuthAny, Scope: "dev", Handler: s.handleObject},
	}
}

// syncApp is one entry of the sync payload.
type syncApp struct {
	AppUUID    string         `json:"appUuid"`
	AppID      string         `json:"appId"`
	Name       string         `json:"name"`
	IsLauncher bool           `json:"isLauncher"`
	Deployment syncDeployment `json:"deployment"`
	Release    SignedRelease  `json:"release"`
	Objects    []syncObject   `json:"objects"`
	Config     *syncAppConfig `json:"config,omitempty"`
}

type syncAppConfig struct {
	Version int               `json:"version"`
	Values  map[string]any    `json:"values"`
	Aliases map[string]string `json:"aliases"`
}

type syncDeployment struct {
	Sequence          int64  `json:"sequence"`
	DesiredGeneration int64  `json:"desiredGeneration"`
	IsRollback        bool   `json:"isRollback"`
	Status            string `json:"status"`
}

// SyncObject kinds (device downloads them in this order: entry last is fine,
// assets are independent).
const (
	ObjectKindEntry   = "entry"
	ObjectKindAsset   = "asset"
	ObjectKindBackend = "backend"
)

type syncObject struct {
	Hash  string `json:"hash"`
	Bytes int64  `json:"bytes"`
	Kind  string `json:"kind"`
}

// handleSync: GET /device/sync (AuthDevice).
func (s *SyncHandler) handleSync(w http.ResponseWriter, r *http.Request) error {
	actor := httpx.ActorFrom(r.Context())
	if actor.Kind != httpx.ActorDevice {
		return httpx.Errorf(httpx.CodeUnauthenticated, "device authentication required")
	}
	resp, err := s.Sync(r.Context(), actor.ID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, resp)
}

// Sync assembles the sync payload for one device (exported so the debug surface
// and tests can build the same document the device gets).
func (s *SyncHandler) Sync(ctx context.Context, deviceID string) (map[string]any, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, invalid("deviceId", "deviceId is required")
	}
	serverID, err := s.ServerID(ctx)
	if err != nil {
		return nil, err
	}
	trust, err := s.signer.TrustRoot(ctx)
	if err != nil {
		return nil, err
	}
	if trust == nil {
		trust = []TrustKey{}
	}

	rotations, err := s.signer.RotationStatements(ctx)
	if err != nil {
		return nil, err
	}
	if rotations == nil {
		rotations = []RotationStatement{}
	}

	apps, err := s.syncApps(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	resp := map[string]any{
		"protocol":       ProtocolVersion,
		"serverId":       serverID,
		"serverTime":     formatTime(s.now()),
		"trustRoot":      trust,
		"trustRotations": rotations,
		"apps":           apps,
		// grants is published by internal/permissions through a SyncExtender;
		// it is always an array so a client can iterate it unconditionally.
		"grants":        []any{},
		"configVersion": 0,
	}
	for _, ext := range s.extenders {
		if err := ext(ctx, deviceID, resp); err != nil {
			return nil, err
		}
	}
	if err := checkSyncCaps(resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// syncWireCaps are the device-sync.v1.json array caps enforced before a
// response is emitted (M6-001): an over-cap server state must fail loudly
// with a typed error, never an invalid wire response.
var syncWireCaps = []struct {
	field string
	limit int
}{
	{"trustRoot", 32},
	{"trustRotations", 32},
	{"apps", 2000},
	{"grants", 512},
}

// checkSyncCaps validates the assembled payload against the wire schema's
// array caps. It must run after every extender has contributed.
func checkSyncCaps(resp map[string]any) error {
	for _, c := range syncWireCaps {
		v, ok := resp[c.field]
		if !ok || v == nil {
			continue
		}
		rv := reflect.ValueOf(v)
		var n int
		switch rv.Kind() {
		case reflect.Slice, reflect.Array:
			n = rv.Len()
		default:
			return httpx.Errorf(httpx.CodeInternal, "device sync %s is not an array", c.field)
		}
		if n > c.limit {
			return httpx.Errorf(httpx.CodeInternal,
				"device sync %s holds %d entries, exceeding the %d-entry wire limit; operator action required",
				c.field, n, c.limit)
		}
	}
	return nil
}

// syncApps returns the live deployment of every active app this device holds.
// Archived apps are skipped, so archiving stops distribution without deleting
// history (AC-06); an app the device has never been deployed to is absent, which
// is how a device learns it has nothing new.
func (s *SyncHandler) syncApps(ctx context.Context, deviceID string) ([]syncApp, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.app_id, d.sequence, d.desired_generation, d.is_rollback, d.status, a.app_key, a.display_name, a.is_launcher
		   FROM deployments d JOIN apps a ON a.id = d.app_id
		  WHERE d.device_id = ? AND a.status = 'active'
		    AND d.sequence = (SELECT MAX(sequence) FROM deployments l
		                       WHERE l.device_id = d.device_id AND l.app_id = d.app_id)
		  ORDER BY a.slug`, deviceID)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "device sync: %v", err)
	}
	defer rows.Close()

	out := []syncApp{}
	for rows.Next() {
		var (
			appUUID, appKey, name, status string
			seq, want                     int64
			rollback, launcher            int
		)
		if err := rows.Scan(&appUUID, &seq, &want, &rollback, &status, &appKey, &name, &launcher); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "device sync: %v", err)
		}
		item, err := s.syncAppFor(ctx, deviceID, appEntry{uuid: appUUID, key: appKey, name: name}, seq, want, status, rollback != 0, launcher != 0)
		if err != nil {
			// One unreadable generation must not withhold the rest of the device's
			// catalogue; the device keeps running what it has (B-04).
			s.log.Warn("device sync: skipping deployment", "app", appKey, "generation", want, "err", err.Error())
			continue
		}
		out = append(out, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "device sync: %v", err)
	}
	return out, nil
}

func (s *SyncHandler) syncAppFor(ctx context.Context, deviceID string, app appEntry, seq, want int64, status string, rollback, launcher bool) (*syncApp, error) {
	gen, err := s.gens.Get(ctx, app.uuid, want)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal([]byte(gen.ManifestJSON), &m); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "device sync: corrupt manifest for %s", app.key)
	}
	item := &syncApp{
		AppUUID:    app.uuid,
		AppID:      app.key,
		Name:       app.name,
		IsLauncher: launcher,
		Deployment: syncDeployment{Sequence: seq, DesiredGeneration: want, IsRollback: rollback, Status: status},
		Release:    gen.Signed(),
		Objects:    s.objectList(ctx, gen, &m),
	}
	if hasConfigSchema(m.ConfigSchema) && s.configs != nil {
		values, aliases, version, err := s.configs.Effective(ctx, app.uuid, &deviceID, m.ConfigSchema)
		if err != nil {
			s.log.Warn("device sync: omitting config", "app", app.key, "generation", want, "err", err.Error())
		} else {
			if values == nil {
				values = map[string]any{}
			}
			if aliases == nil {
				aliases = map[string]string{}
			}
			item.Config = &syncAppConfig{
				Version: version,
				Values:  values,
				Aliases: aliases,
			}
		}
	}
	return item, nil
}

func hasConfigSchema(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

type appEntry struct{ uuid, key, name string }

// objectList is what the device must download for this generation. Sizes come
// from the signed manifest (the device re-hashes every object anyway); the
// backend image size comes from the object store because the manifest does not
// record it.
func (s *SyncHandler) objectList(ctx context.Context, gen *Generation, m *Manifest) []syncObject {
	out := []syncObject{{Hash: m.EntryObject, Bytes: m.EntryBytes, Kind: ObjectKindEntry}}
	for _, a := range m.Assets {
		out = append(out, syncObject{Hash: a.Hash, Bytes: a.Bytes, Kind: ObjectKindAsset})
	}
	if gen.BackendObject != "" {
		out = append(out, syncObject{Hash: gen.BackendObject, Bytes: s.objectBytes(ctx, gen.BackendObject), Kind: ObjectKindBackend})
	}
	return out
}

func (s *SyncHandler) objectBytes(ctx context.Context, hash string) int64 {
	rc, size, err := s.objs.Open(ctx, hash)
	if err != nil {
		return 0
	}
	_ = rc.Close()
	return size
}

// JSON types of the device-ack.v1.json properties, as checked by decodeAckBody.
const (
	ackString  = iota // type string
	ackInteger        // type integer
	ackUUID           // type string, format uuid
)

// ackField is one property of device-ack.v1.json.
type ackField struct {
	field    string
	kind     int
	required bool
}

// deviceAckFields is the property list of protocol/schemas/device-ack.v1.json
// (additionalProperties false, and no property allows null). The schema is checked
// against the raw JSON before the Go struct is filled, because decoding
// `"observedGeneration": null` into a *int64 would silently give "absent"
// (M6-002).
var deviceAckFields = []ackField{
	{"appUuid", ackUUID, true},
	{"sequence", ackInteger, true},
	{"status", ackString, true},
	{"observedGeneration", ackInteger, false},
	{"detail", ackString, false},
}

// canonicalUUIDRe is the canonical hyphenated 8-4-4-4-12 UUID form (upper- or
// lowercase hex) that JSON Schema `"format": "uuid"` means (RFC 9562 §4). It is
// checked in addition to uuid.Parse, which also accepts braces, the urn:uuid:
// prefix and hyphen-free hex that the schema does not allow (M6-002).
var canonicalUUIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// decodeAckBody decodes a POST /device/ack body against device-ack.v1.json
// structurally (unknown field, null where the schema disallows it, wrong JSON
// type, missing required, non-canonical UUID) before the value/transition rules
// in validateAck run. Every rejection names the field it came from.
func decodeAckBody(r *http.Request) (Ack, error) {
	var a Ack
	var raw map[string]json.RawMessage
	if err := httpx.DecodeJSON(r, &raw); err != nil {
		return a, err
	}
	for _, field := range slices.Sorted(maps.Keys(raw)) {
		if !slices.ContainsFunc(deviceAckFields, func(f ackField) bool { return f.field == field }) {
			return a, invalid(field, "unknown field %q", field)
		}
	}
	for _, spec := range deviceAckFields {
		v, ok := raw[spec.field]
		if !ok {
			if spec.required {
				return a, invalid(spec.field, "%s is required", spec.field)
			}
			continue
		}
		if string(bytes.TrimSpace(v)) == "null" {
			return a, invalid(spec.field, "%s must not be null", spec.field)
		}
		var (
			s string
			n int64
		)
		switch spec.kind {
		case ackString, ackUUID:
			if err := json.Unmarshal(v, &s); err != nil {
				return a, invalid(spec.field, "%s must be a string", spec.field)
			}
			if spec.kind == ackUUID && !canonicalUUIDRe.MatchString(s) {
				return a, invalid(spec.field, "%s must be a canonical hyphenated UUID", spec.field)
			}
		case ackInteger:
			if err := json.Unmarshal(v, &n); err != nil {
				return a, invalid(spec.field, "%s must be an integer", spec.field)
			}
		}
		switch spec.field {
		case "appUuid":
			a.AppID = s
		case "status":
			a.Status = s
		case "detail":
			a.Detail = s
		case "sequence":
			a.Sequence = n
		case "observedGeneration":
			a.ObservedGeneration = &n // n is a fresh variable on every iteration
		}
	}
	return a, nil
}

// handleAck: POST /device/ack (AuthDevice), body protocol/schemas/device-ack.v1.json.
func (s *SyncHandler) handleAck(w http.ResponseWriter, r *http.Request) error {
	actor := httpx.ActorFrom(r.Context())
	if actor.Kind != httpx.ActorDevice {
		return httpx.Errorf(httpx.CodeUnauthenticated, "device authentication required")
	}
	ack, err := decodeAckBody(r)
	if err != nil {
		return err
	}
	dep, err := s.deployer.Ack(r.Context(), actor.ID, ack)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, dep)
}

// handleObject: GET /objects/{hash}. A device only gets objects referenced by a
// generation currently deployed to it (its live deployment or its last healthy
// one); any other hash answers NOT_FOUND so the endpoint cannot be used to probe
// what other devices or apps hold (SEC IDOR). An admin with the dev scope gets
// every object.
func (s *SyncHandler) handleObject(w http.ResponseWriter, r *http.Request) error {
	actor := httpx.ActorFrom(r.Context())
	hash := r.PathValue("hash")
	switch actor.Kind {
	case httpx.ActorDevice:
		allowed, err := s.hashesForDevice(r.Context(), actor.ID)
		if err != nil {
			return err
		}
		if !allowed[hash] {
			return httpx.Errorf(httpx.CodeNotFound, "object %s is not deployed to this device", redactShort(hash))
		}
	case httpx.ActorAdmin:
		if !actor.HasScope("dev") {
			return httpx.Errorf(httpx.CodeForbidden, "missing dev scope")
		}
	default:
		return httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
	}
	if err := checkObjectHash(hash); err != nil {
		return err
	}
	rc, size, err := s.objs.Open(r.Context(), hash)
	if err != nil {
		return err
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", itoa(size))
	w.Header().Set("X-Content-SHA256", hash)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, err = io.Copy(w, rc)
	return err
}

// hashesForDevice is the set of object hashes this device may download: the entry,
// asset and backend objects of the generation in each of its live deployments and
// of each app's most recent healthy deployment (the release it would fall back to
// locally, G-02). Source archives are never device-visible (G-01 keeps them for
// the admin extract commands).
func (s *SyncHandler) hashesForDevice(ctx context.Context, deviceID string) (map[string]bool, error) {
	refs, err := s.deployedGenerations(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(refs)*4)
	for _, ref := range refs {
		gen, err := s.gens.Get(ctx, ref.appUUID, ref.generation)
		if err != nil {
			s.log.Warn("objects: undeployable generation", "app", ref.appUUID, "generation", ref.generation,
				"err", err.Error())
			continue
		}
		var m Manifest
		if err := json.Unmarshal([]byte(gen.ManifestJSON), &m); err != nil {
			continue
		}
		out[m.EntryObject] = true
		for _, a := range m.Assets {
			out[a.Hash] = true
		}
		if gen.BackendObject != "" {
			out[gen.BackendObject] = true
		}
	}
	return out, nil
}

type genRef struct {
	appUUID    string
	generation int64
}

// deployedGenerations lists the live deployment and the newest healthy deployment
// of every app this device holds.
func (s *SyncHandler) deployedGenerations(ctx context.Context, deviceID string) ([]genRef, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT app_id, desired_generation FROM deployments d
		  WHERE device_id = ?
		    AND (sequence = (SELECT MAX(sequence) FROM deployments l
		                     WHERE l.device_id = d.device_id AND l.app_id = d.app_id)
		         OR (status = 'healthy' AND sequence = (SELECT MAX(sequence) FROM deployments h
		                     WHERE h.device_id = d.device_id AND h.app_id = d.app_id AND h.status = 'healthy')))`,
		deviceID)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "objects: deployments: %v", err)
	}
	defer rows.Close()
	var out []genRef
	seen := map[genRef]bool{}
	for rows.Next() {
		var ref genRef
		if err := rows.Scan(&ref.appUUID, &ref.generation); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "objects: deployments: %v", err)
		}
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "objects: deployments: %v", err)
	}
	return out, nil
}

// serverID reads the single servers row (internal/store owns that table).
func (s *SyncHandler) serverID(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM servers ORDER BY created_at, id LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInternal, "device sync: server id: %v", err)
	}
	return id, nil
}

// checkObjectHash mirrors objects.CheckHash without importing that package.
func checkObjectHash(hash string) error {
	if len(hash) != 71 || !strings.HasPrefix(hash, "sha256:") {
		return invalid("hash", "invalid object hash")
	}
	for i := 7; i < len(hash); i++ {
		c := hash[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return invalid("hash", "invalid object hash")
		}
	}
	return nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
