package connections

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

func TestParseProcNetIPv4AndIPv6(t *testing.T) {
	tcp4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1 0000000000000000 100 0 0 10 0
   1: 0100007F:01BB 0A0000C0:C001 01 00000000:00000000 02:00000000 00000000    33        0 23456 2 0000000000000000 20 4 30 10 -1
`
	owners := map[string]procOwner{
		"12345": {pid: 2077, name: "sshd"},
		"23456": {pid: 902, name: "nginx"},
	}
	got := ParseProcNet("tcp", false, tcp4, owners)
	if len(got) != 2 {
		t.Fatalf("expected 2 tcp4 entries, got %d", len(got))
	}
	if got[0].LocalAddr != "0.0.0.0" || got[0].LocalPort != 22 || got[0].State != "LISTEN" || got[0].PID != 2077 || got[0].Process != "sshd" {
		t.Fatalf("unexpected listen entry: %+v", got[0])
	}
	if got[1].LocalAddr != "127.0.0.1" || got[1].LocalPort != 443 || got[1].RemoteAddr != "192.0.0.10" || got[1].RemotePort != 49153 || got[1].State != "ESTABLISHED" {
		t.Fatalf("unexpected established entry: %+v", got[1])
	}

	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0050 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 99999 1 0000000000000000 100 0 0 10 0
   1: 0000000000000000FFFF00000100007F:1F90 0000000000000000FFFF00000200007F:9C40 06 00000000:00000000 03:00000000 00000000     0        0 0 3 0000000000000000
`
	got6 := ParseProcNet("tcp6", true, tcp6, owners)
	if len(got6) != 2 {
		t.Fatalf("expected 2 tcp6 entries, got %d", len(got6))
	}
	if got6[0].LocalAddr != "::" || got6[0].LocalPort != 80 || got6[0].State != "LISTEN" {
		t.Fatalf("unexpected tcp6 listen entry: %+v", got6[0])
	}
	if got6[1].LocalAddr != "127.0.0.1" || got6[1].RemoteAddr != "127.0.0.2" || got6[1].State != "TIME_WAIT" {
		t.Fatalf("unexpected mapped tcp6 entry: %+v", got6[1])
	}
}

func TestServiceFilteringAndStaleness(t *testing.T) {
	svc := NewService()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }

	serverID := contracts.ServerID("server-test-000001")
	snap := contracts.NetworkConnectionsSnapshot{
		ObservedAt: now.Add(-5 * time.Second),
		Summary:    contracts.ConnectionSummary{Total: 3, Established: 1, Listening: 2, UDP: 1},
		Items: []contracts.NetworkConnection{
			{Protocol: "tcp", LocalAddr: "0.0.0.0", LocalPort: 22, RemoteAddr: "0.0.0.0", RemotePort: 0, State: "LISTEN", PID: 200, Process: "sshd"},
			{Protocol: "tcp", LocalAddr: "10.0.0.5", LocalPort: 443, RemoteAddr: "203.0.113.10", RemotePort: 54321, State: "ESTABLISHED", PID: 902, Process: "nginx"},
			{Protocol: "udp", LocalAddr: "0.0.0.0", LocalPort: 53, RemoteAddr: "0.0.0.0", RemotePort: 0, State: "LISTEN", PID: 55, Process: "systemd-resolve"},
		},
	}
	if !svc.Record(serverID, snap) {
		t.Fatal("expected snapshot to be recorded")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers/server-test-000001/connections?view=listening&protocol=tcp&search=sshd", nil)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var resp Response
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Available || resp.Stale || resp.Matched != 1 || resp.Items[0].Process != "sshd" {
		t.Fatalf("unexpected filtered response: %+v", resp)
	}

	// Advance clock past StaleAfter.
	svc.now = func() time.Time { return now.Add(time.Minute) }
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/servers/server-test-000001/connections?view=active", nil)
	rec2 := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec2, req2)
	var resp2 Response
	if err := json.NewDecoder(rec2.Body).Decode(&resp2); err != nil {
		t.Fatalf("decode2: %v", err)
	}
	if !resp2.Stale || resp2.Matched != 1 || resp2.Items[0].State != "ESTABLISHED" {
		t.Fatalf("unexpected stale response: %+v", resp2)
	}
}
