package devices

import (
	"net/http"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
)

func (s *Service) handleCapabilities(w http.ResponseWriter, r *http.Request) error {
	if _, err := adminActor(r); err != nil {
		return err
	}
	device, err := s.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	registry, err := permissions.LoadEmbedded()
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"deviceId": device.ID, "platform": device.Platform, "source": "registry", "capabilities": registry.Catalog(device.Platform),
	})
}
