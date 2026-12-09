package fleet

import (
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Real-kia/payesh/internal/monitoring"
)

func (a *API) fleetTraffic(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now()
	switch r.URL.Path {
	case "/api/v1/fleet/traffic":
		if r.Method == http.MethodGet {
			midHours := 0
			if raw := r.URL.Query().Get("mid_hours"); raw != "" {
				parsed, err := strconv.Atoi(raw)
				if err != nil || parsed < 0 || parsed > 168 {
					writeFleetError(w, 400, "invalid_query", "mid_hours must be a whole number from 0 to 168", false)
					return
				}
				midHours = parsed
			}
			history, err := a.store.FleetTrafficHistoryDetail(ctx, now, r.URL.Query().Get("tag"), midHours)
			if err != nil {
				writeFleetError(w, 503, "traffic_unavailable", "fleet traffic history could not be loaded", true)
				return
			}
			// A week of five-minute points is large; compress it for slow links.
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Vary", "Accept-Encoding")
				w.WriteHeader(200)
				zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
				_ = json.NewEncoder(zw).Encode(history)
				_ = zw.Close()
				return
			}
			writeStorageJSON(w, 200, history)
			return
		}
	case "/api/v1/settings/fleet-traffic":
		switch r.Method {
		case http.MethodGet:
			settings, err := a.fleetTrafficSettings(r)
			if err != nil {
				writeFleetError(w, 503, "traffic_unavailable", "fleet traffic settings could not be loaded", true)
				return
			}
			writeStorageJSON(w, 200, settings)
			return
		case http.MethodPut:
			principal, ok := a.sessions.Authenticate(r)
			if !ok || principal.Role != "owner" {
				writeFleetError(w, 403, "owner_required", "only the owner can change fleet traffic settings", false)
				return
			}
			var request struct {
				Enabled     *bool `json:"enabled"`
				FineSeconds *int  `json:"fine_seconds"`
			}
			if !decode(w, r, &request) {
				return
			}
			if request.Enabled == nil && request.FineSeconds == nil {
				writeFleetError(w, 400, "invalid_settings", "enabled or fine_seconds is required", false)
				return
			}
			if request.FineSeconds != nil && !monitoring.ValidFleetFineSeconds(*request.FineSeconds) {
				writeFleetError(w, 400, "invalid_settings", "fine_seconds must be 60 or 300", false)
				return
			}
			if request.Enabled != nil {
				if err := a.store.SetFleetTrafficEnabled(ctx, *request.Enabled, now); err != nil {
					writeFleetError(w, 503, "traffic_unavailable", "fleet traffic settings could not be saved", true)
					return
				}
			}
			if request.FineSeconds != nil {
				if enabled, err := a.store.FleetTrafficEnabled(ctx); err != nil || !enabled {
					writeFleetError(w, 409, "recording_off", "turn on fleet traffic history before changing its detail", false)
					return
				}
				if err := a.store.SetFleetTrafficFineSeconds(ctx, *request.FineSeconds); err != nil {
					writeFleetError(w, 503, "traffic_unavailable", "fleet traffic settings could not be saved", true)
					return
				}
			}
			settings, err := a.fleetTrafficSettings(r)
			if err != nil {
				writeFleetError(w, 503, "traffic_unavailable", "fleet traffic settings could not be loaded", true)
				return
			}
			writeStorageJSON(w, 200, settings)
			return
		}
	}
	writeFleetError(w, 405, "method_not_allowed", "method not allowed", false)
}

type fleetTrafficSettings struct {
	Enabled     bool `json:"enabled"`
	FineSeconds int  `json:"fine_seconds"`
}

func (a *API) fleetTrafficSettings(r *http.Request) (fleetTrafficSettings, error) {
	enabled, err := a.store.FleetTrafficEnabled(r.Context())
	if err != nil {
		return fleetTrafficSettings{}, err
	}
	seconds, err := a.store.FleetTrafficFineSeconds(r.Context())
	return fleetTrafficSettings{Enabled: enabled, FineSeconds: seconds}, err
}
