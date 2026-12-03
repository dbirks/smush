// Package releases holds the release-pipeline primitives: the release manifest
// model (B-03), RFC 8785 canonicalisation, the Ed25519 deployment signing key
// and its verification path (A-03), bundle validation, and the immutable
// generations table. Deployment staging and HTTP routes are a separate
// workstream; nothing here touches the network.
package releases

import "encoding/json"

// Alg is the only signature algorithm in V1; it is a const in
// protocol/schemas/signed-release.v1.json.
const Alg = "Ed25519"

// SchemaVersion is the only manifest schema version in V1.
const SchemaVersion = 1

// UIProtocolVersion is the only UI protocol version in V1.
const UIProtocolVersion = 1

// Asset is one immutable bundle asset addressed by content hash.
type Asset struct {
	Path  string `json:"path"`
	Hash  string `json:"hash"`
	Bytes int64  `json:"bytes"`
}

// Backend declares how the app's server-side component runs.
type Backend struct {
	Kind   string `json:"kind"`
	Object string `json:"object,omitempty"`
	Image  string `json:"image,omitempty"`
	// Jobs are the job kinds the backend implements (J-01, ARCHITECTURE §12).
	Jobs []BackendJob `json:"jobs,omitempty"`
}

// BackendJob declares one app job kind (smush.toml [[backend.jobs]]).
type BackendJob struct {
	Type        string `json:"type"`
	SafeToRetry bool   `json:"safeToRetry,omitempty"`
}

// Manifest is the unsigned release manifest (B-03, protocol/schemas/manifest.v1.json).
// Field names and JSON tags must stay identical to the schema; the signed bytes
// are the RFC 8785 canonicalisation of this object.
type Manifest struct {
	SchemaVersion         int             `json:"schemaVersion"`
	AppID                 string          `json:"appId"`
	AppUUID               string          `json:"appUuid"`
	DisplayName           string          `json:"displayName,omitempty"`
	Generation            int64           `json:"generation"`
	ParentGeneration      *int64          `json:"parentGeneration"`
	RuntimeRange          string          `json:"runtimeRange"`
	SDKVersion            string          `json:"sdkVersion"`
	UIProtocolVersion     int             `json:"uiProtocolVersion"`
	Targets               []string        `json:"targets"`
	EntryKind             string          `json:"entryKind"`
	EntryObject           string          `json:"entryObject"`
	EntryBytes            int64           `json:"entryBytes"`
	Assets                []Asset         `json:"assets"`
	RequestedCapabilities []string        `json:"requestedCapabilities"`
	StorageSchemaVersion  int             `json:"storageSchemaVersion"`
	ConfigSchema          json.RawMessage `json:"configSchema,omitempty"`
	Backend               *Backend        `json:"backend,omitempty"`
	SourceObject          string          `json:"sourceObject,omitempty"`
	CreatedAt             string          `json:"createdAt"`
}

// SignedRelease is what devices receive: the signed manifest text verbatim plus
// the detached signature. The signature is verified over the UTF-8 bytes of
// Manifest before it is parsed (A-03).
type SignedRelease struct {
	Manifest  string `json:"manifest"`
	Signature string `json:"signature"`
	KeyID     string `json:"keyId"`
	Alg       string `json:"alg"`
}

// TrustKey is one pinned signing key offered to devices during enrollment.
type TrustKey struct {
	KeyID     string `json:"keyId"`
	PublicKey string `json:"publicKey"`
	Status    string `json:"status"`
}
