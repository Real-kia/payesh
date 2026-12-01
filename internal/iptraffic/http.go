package iptraffic

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
)

type Service struct {
	Store *monitoring.Store
}

func NewService(store *monitoring.Store) *Service {
	return &Service{Store: store}
}

func (s *Service) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

type Item struct {
	IP           string  `json:"ip"`
	Family       string  `json:"family"`
	RxBytes      uint64  `json:"rx_bytes"`
	TxBytes      uint64  `json:"tx_bytes"`
	TotalBytes   uint64  `json:"total_bytes"`
	RxPackets    uint64  `json:"rx_packets"`
	TxPackets    uint64  `json:"tx_packets"`
	RxBps        float64 `json:"rx_bps"`
	TxBps        float64 `json:"tx_bps"`
	TotalBps     float64 `json:"total_bps"`
	SharePercent float64 `json:"share_percent"`
	ObservedAt   string  `json:"observed_at"`
	Continuity   string  `json:"continuity"`
	Reason       string  `json:"reason,omitempty"`
}

type Response struct {
	ServerID     contracts.ServerID `json:"server_id"`
	TotalRxBytes uint64             `json:"total_rx_bytes"`
	TotalTxBytes uint64             `json:"total_tx_bytes"`
	TotalBytes   uint64             `json:"total_bytes"`
	TotalRxBps   float64            `json:"total_rx_bps"`
	TotalTxBps   float64            `json:"total_tx_bps"`
	Items        []Item             `json:"items"`
}

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/v1/servers/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/"), "/")
	if len(parts) != 2 || parts[1] != "ip-traffic" || !serverIDPattern.MatchString(parts[0]) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET is supported", false)
		return
	}
	if s == nil || s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "ip traffic store is not configured", true)
		return
	}
	serverID := contracts.ServerID(parts[0])
	var since time.Time
	query := r.URL.Query()
	now := time.Now()
	if raw := query.Get("since"); raw != "" {
		var err error
		since, err = time.Parse(time.RFC3339, raw)
		if err != nil || query.Has("window") || since.After(now) || since.Before(now.Add(-time.Hour)) {
			writeError(w, http.StatusBadRequest, "invalid_since", "since must be an RFC3339 timestamp within the past hour and cannot be combined with window", false)
			return
		}
	}
	if window := query.Get("window"); window != "" {
		switch window {
		case "5m", "15m", "1h":
			duration, _ := time.ParseDuration(window)
			since = now.Add(-duration)
		default:
			writeError(w, http.StatusBadRequest, "invalid_window", "window must be 5m, 15m, or 1h", false)
			return
		}
	}
	rows, err := s.Store.QueryIPTrafficObservations(r.Context(), serverID, since)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "storage_error", "could not read ip traffic observations", true)
		return
	}
	resp := BuildResponse(serverID, rows, r.URL.Query().Get("sort"))
	writeJSON(w, http.StatusOK, resp)
}

// BuildResponse aggregates and ranks per-IP observations by traffic volume or rate.
func BuildResponse(serverID contracts.ServerID, rows []monitoring.IPTrafficObservation, sortBy string) Response {
	resp := Response{
		ServerID: serverID,
		Items:    make([]Item, 0, len(rows)),
	}
	for _, row := range rows {
		totalBytes := row.RxBytes + row.TxBytes
		totalBps := row.RxBps + row.TxBps
		resp.TotalRxBytes += row.RxBytes
		resp.TotalTxBytes += row.TxBytes
		resp.TotalBytes += totalBytes
		resp.TotalRxBps += row.RxBps
		resp.TotalTxBps += row.TxBps
		resp.Items = append(resp.Items, Item{
			IP:         row.IP,
			Family:     row.Family,
			RxBytes:    row.RxBytes,
			TxBytes:    row.TxBytes,
			TotalBytes: totalBytes,
			RxPackets:  row.RxPackets,
			TxPackets:  row.TxPackets,
			RxBps:      row.RxBps,
			TxBps:      row.TxBps,
			TotalBps:   totalBps,
			ObservedAt: monitoring.FormatPersistedTime(row.ObservedAt),
			Continuity: row.Continuity,
			Reason:     row.Reason,
		})
	}
	if resp.TotalBytes > 0 {
		for i := range resp.Items {
			resp.Items[i].SharePercent = (float64(resp.Items[i].TotalBytes) / float64(resp.TotalBytes)) * 100
		}
	}
	sort.Slice(resp.Items, func(i, j int) bool {
		a, b := resp.Items[i], resp.Items[j]
		if sortBy == "rate" {
			if a.TotalBps != b.TotalBps {
				return a.TotalBps > b.TotalBps
			}
			if a.TotalBytes != b.TotalBytes {
				return a.TotalBytes > b.TotalBytes
			}
			return a.IP < b.IP
		}
		if a.TotalBytes != b.TotalBytes {
			return a.TotalBytes > b.TotalBytes
		}
		if a.TotalBps != b.TotalBps {
			return a.TotalBps > b.TotalBps
		}
		return a.IP < b.IP
	})
	return resp
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string, retryable bool) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":      code,
			"message":   message,
			"retryable": retryable,
		},
	})
}
