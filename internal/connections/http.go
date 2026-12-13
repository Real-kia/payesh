package connections

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

var serverIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{16,128}$`)

// StaleAfter marks a cached connection snapshot as stale in the API response.
const StaleAfter = 30 * time.Second

// Response is returned by GET /api/v1/servers/{serverId}/connections.
type Response struct {
	ServerID   contracts.ServerID          `json:"server_id"`
	Available  bool                        `json:"available"`
	Stale      bool                        `json:"stale"`
	ObservedAt *time.Time                  `json:"observed_at,omitempty"`
	Truncated  bool                        `json:"truncated"`
	Summary    contracts.ConnectionSummary `json:"summary"`
	Matched    int                         `json:"matched"`
	Items      []contracts.NetworkConnection `json:"items"`
}

// Service caches the latest live connection snapshot reported by each node
// and serves filtered views over HTTP.
type Service struct {
	mu        sync.RWMutex
	snapshots map[contracts.ServerID]contracts.NetworkConnectionsSnapshot
	now       func() time.Time
}

func NewService() *Service {
	return &Service{
		snapshots: make(map[contracts.ServerID]contracts.NetworkConnectionsSnapshot),
		now:       func() time.Time { return time.Now().UTC() },
	}
}

// Record stores the latest snapshot for a server. Older snapshots are ignored.
func (s *Service) Record(serverID contracts.ServerID, snapshot contracts.NetworkConnectionsSnapshot) bool {
	if s == nil || !serverIDPattern.MatchString(string(serverID)) {
		return false
	}
	if snapshot.ObservedAt.IsZero() {
		return false
	}
	if len(snapshot.Items) > MaxConnections {
		snapshot.Items = snapshot.Items[:MaxConnections]
		snapshot.Truncated = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.snapshots[serverID]; ok && !snapshot.ObservedAt.After(existing.ObservedAt) {
		return false
	}
	s.snapshots[serverID] = snapshot
	return true
}

// Forget removes a server's cached snapshot (for example when deleted).
func (s *Service) Forget(serverID contracts.ServerID) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.snapshots, serverID)
	s.mu.Unlock()
}

// Handler returns the HTTP handler for /api/v1/servers/{serverId}/connections.
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/v1/servers/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/"), "/")
	if len(parts) != 2 || parts[1] != "connections" || !serverIDPattern.MatchString(parts[0]) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET is supported", false)
		return
	}
	serverID := contracts.ServerID(parts[0])
	q := r.URL.Query()
	view := strings.ToLower(strings.TrimSpace(q.Get("view")))
	protocol := strings.ToLower(strings.TrimSpace(q.Get("protocol")))
	stateFilter := strings.ToUpper(strings.TrimSpace(q.Get("state")))
	search := strings.ToLower(strings.TrimSpace(q.Get("search")))

	s.mu.RLock()
	snapshot, ok := s.snapshots[serverID]
	s.mu.RUnlock()

	if !ok {
		writeJSON(w, http.StatusOK, Response{
			ServerID:  serverID,
			Available: false,
			Items:     []contracts.NetworkConnection{},
		})
		return
	}

	items := make([]contracts.NetworkConnection, 0, len(snapshot.Items))
	for _, item := range snapshot.Items {
		if !matchesView(item, view) {
			continue
		}
		if protocol != "" && protocol != "all" {
			if protocol == "tcp" && !strings.HasPrefix(item.Protocol, "tcp") {
				continue
			} else if protocol == "udp" && !strings.HasPrefix(item.Protocol, "udp") {
				continue
			} else if protocol != "tcp" && protocol != "udp" && item.Protocol != protocol {
				continue
			}
		}
		if stateFilter != "" && stateFilter != "ALL" && !strings.EqualFold(item.State, stateFilter) {
			continue
		}
		if search != "" && !matchesSearch(item, search) {
			continue
		}
		items = append(items, item)
	}

	observedAt := snapshot.ObservedAt
	stale := s.now().Sub(observedAt) > StaleAfter
	writeJSON(w, http.StatusOK, Response{
		ServerID:   serverID,
		Available:  true,
		Stale:      stale,
		ObservedAt: &observedAt,
		Truncated:  snapshot.Truncated,
		Summary:    snapshot.Summary,
		Matched:    len(items),
		Items:      items,
	})
}

func matchesView(c contracts.NetworkConnection, view string) bool {
	switch view {
	case "", "all":
		return true
	case "listening":
		return c.State == "LISTEN"
	case "active":
		return c.State != "LISTEN"
	default:
		return true
	}
}

func matchesSearch(c contracts.NetworkConnection, search string) bool {
	if strings.Contains(strings.ToLower(c.LocalAddr), search) ||
		strings.Contains(strings.ToLower(c.RemoteAddr), search) ||
		strings.Contains(strings.ToLower(c.Protocol), search) ||
		strings.Contains(strings.ToLower(c.State), search) ||
		strings.Contains(strings.ToLower(c.Process), search) {
		return true
	}
	if strconv.Itoa(int(c.LocalPort)) == search || strconv.Itoa(int(c.RemotePort)) == search {
		return true
	}
	if c.PID > 0 && strconv.Itoa(c.PID) == search {
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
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
