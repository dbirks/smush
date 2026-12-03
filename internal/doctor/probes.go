package doctor

import (
	"context"
	"errors"

	"github.com/dbirks/smush/internal/backend/oci"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/web"
)

// defaultAssetsProbe is the production Options.Assets: the embedded console is present when
// internal/web finds a built dist/index.html.
func defaultAssetsProbe() bool { return web.HasDistAssets() }

// ociProbeImage is a syntactically pinned image reference with an all-zero digest. The OCI driver's
// Validate runs its own availability probe — `podman info --format json` plus the rootless requirement —
// before it looks at the bundle, so any UNAVAILABLE error is exactly the availability verdict and
// anything else means the runtime answered. Nothing is pulled, started or written.
const ociProbeImage = "smush-doctor-probe@sha256:0000000000000000000000000000000000000000000000000000000000000000"

// ociAvailable reuses internal/backend/oci's availability probe instead of re-implementing the podman
// invocation and the rootless requirement (BE-01).
func ociAvailable(ctx context.Context) error {
	err := oci.New(oci.Config{}).Validate(ctx, []byte(ociProbeImage))
	if err == nil {
		return nil
	}
	var p *httpx.Problem
	if errors.As(err, &p) && p.Code != httpx.CodeUnavailable {
		return nil // the runtime answered; only the pinned-image bundle failed validation
	}
	return err
}
