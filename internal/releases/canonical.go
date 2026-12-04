package releases

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/dbirks/smush/internal/httpx"
	jcs "github.com/gowebpki/jcs"
)

// Canonical returns the RFC 8785 (JCS) bytes of m. The manifest is normalised
// first: assets sorted by path, targets and requested capabilities sorted
// lexicographically by UTF-8 bytes, so that two producers describing the same
// release sign exactly the same bytes. m itself is not modified; the caller's
// slices keep their order.
func Canonical(m *Manifest) ([]byte, error) {
	if m == nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "nil manifest")
	}
	return canonicalValue(normalize(m))
}

// canonicalValue marshals v and applies RFC 8785 canonicalisation. It is used
// for manifests and for rotation statements, where key order and number
// formatting must be reproducible in Swift/Kotlin/TS too.
func canonicalValue(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "manifest JSON: %v", err)
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "canonicalise (RFC 8785): %v", err)
	}
	return canonical, nil
}

// normalize returns a copy of m with every array the producer may have ordered
// differently put into canonical order.
func normalize(m *Manifest) *Manifest {
	out := *m
	if m.Assets != nil {
		// make+copy, not append([]Asset(nil), ...): an empty (non-nil) slice must stay [] in the
		// canonical bytes, or a manifest with "assets": [] would canonicalise to null and fail Verify.
		out.Assets = make([]Asset, len(m.Assets))
		copy(out.Assets, m.Assets)
		sort.Slice(out.Assets, func(i, j int) bool { return out.Assets[i].Path < out.Assets[j].Path })
	}
	out.Targets = sortedStrings(m.Targets)
	out.RequestedCapabilities = sortedStrings(m.RequestedCapabilities)
	return &out
}

func sortedStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in)) // keeps [] as [] (see normalize)
	copy(out, in)
	sort.Strings(out)
	return out
}

// ManifestHash returns "sha256:<hex>" over the canonical manifest bytes.
func ManifestHash(canonical []byte) string {
	return hashOf(canonical)
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
