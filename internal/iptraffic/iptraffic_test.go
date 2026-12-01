package iptraffic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
)

func TestNormalizeTargetsFiltersAndOrdersRealIPs(t *testing.T) {
	targets := NormalizeTargets([]string{
		"127.0.0.1",
		"::1",
		"fe80::1",
		"169.254.1.10",
		"224.0.0.1",
		"0.0.0.0",
		"10.0.0.5",
		"203.0.113.20",
		"::ffff:198.51.100.10",
		"198.51.100.10",
		"2001:db8::2",
		"not-an-ip",
	})
	if len(targets) != 4 {
		t.Fatalf("expected 4 targets, got %d: %+v", len(targets), targets)
	}
	want := []IPTarget{
		{IP: "198.51.100.10", Family: "ipv4"},
		{IP: "203.0.113.20", Family: "ipv4"},
		{IP: "2001:db8::2", Family: "ipv6"},
		{IP: "10.0.0.5", Family: "ipv4"},
	}
	for i := range want {
		if targets[i] != want[i] {
			t.Fatalf("target[%d] = %+v, want %+v", i, targets[i], want[i])
		}
	}
}

type fakeRunner struct {
	calls [][]string
	run   func(args []string, input []byte) (CommandResult, error)
}

func (f *fakeRunner) Run(_ context.Context, args []string, input []byte) (CommandResult, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	return f.run(args, input)
}

func TestNftBackendApplyAndSnapshotTextFallback(t *testing.T) {
	targets := []IPTarget{
		{IP: "198.51.100.10", Family: "ipv4"},
		{IP: "2001:db8::1", Family: "ipv6"},
	}
	gen := targetsGeneration(targets)
	var appliedScript string
	runner := &fakeRunner{
		run: func(args []string, input []byte) (CommandResult, error) {
			joined := strings.Join(args, " ")
			switch joined {
			case "--json list table inet " + OwnedTable:
				return CommandResult{Stderr: []byte("Error: No such file or directory")}, context.DeadlineExceeded
			case "--check -f -":
				appliedScript = string(input)
				return CommandResult{}, nil
			case "-f -":
				return CommandResult{}, nil
			}
			return CommandResult{}, nil
		},
	}
	backend := NftBackend{Runner: runner, Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }}
	if err := backend.Apply(context.Background(), targets, gen); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !strings.Contains(appliedScript, `ip daddr 198.51.100.10 counter name`) || !strings.Contains(appliedScript, `ip6 saddr 2001:db8::1 counter name`) {
		t.Fatalf("unexpected ruleset:\n%s", appliedScript)
	}

	// Simulate nftables 1.0.2 JSON omitting counter comments, falling back to text output.
	runner.run = func(args []string, _ []byte) (CommandResult, error) {
		switch strings.Join(args, " ") {
		case "--json list table inet " + OwnedTable:
			return CommandResult{Stdout: []byte(`{"nftables":[{"table":{"family":"inet","name":"payesh_ip_traffic"}}]}`)}, nil
		case "list table inet " + OwnedTable:
			return CommandResult{Stdout: []byte("table inet payesh_ip_traffic {\n\tcomment \"payesh-owned:ip-traffic:v1\"\n}\n")}, nil
		case "--json list counters table inet " + OwnedTable:
			return CommandResult{Stdout: []byte(`{"nftables":[{"counter":{"name":"c1","packets":10,"bytes":1000}}]}`)}, nil
		case "list counters table inet " + OwnedTable:
			return CommandResult{Stdout: []byte(`table inet payesh_ip_traffic {
	counter ip_a_rx {
		comment "` + counterComment(gen, "198.51.100.10", Inbound) + `"
		packets 10 bytes 2048
	}
	counter ip_a_tx {
		comment "` + counterComment(gen, "198.51.100.10", Outbound) + `"
		packets 5 bytes 1024
	}
	counter ip_b_rx {
		comment "` + counterComment(gen, "2001:db8::1", Inbound) + `"
		packets 2 bytes 512
	}
}`)}, nil
		}
		return CommandResult{}, nil
	}
	counters, err := backend.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(counters) != 3 {
		t.Fatalf("expected 3 counters, got %d", len(counters))
	}
	if counters[0].IP != "198.51.100.10" || counters[0].Bytes != 2048 || counters[2].IP != "2001:db8::1" || counters[2].Bytes != 512 {
		t.Fatalf("unexpected counters: %+v", counters)
	}
}

type fakeBackend struct {
	applied [][]IPTarget
	removed int
	snaps   [][]Counter
}

func (b *fakeBackend) Apply(_ context.Context, targets []IPTarget, _ string) error {
	b.applied = append(b.applied, targets)
	return nil
}

func (b *fakeBackend) Remove(_ context.Context) error {
	b.removed++
	return nil
}

func (b *fakeBackend) Snapshot(_ context.Context) ([]Counter, error) {
	out := b.snaps[0]
	if len(b.snaps) > 1 {
		b.snaps = b.snaps[1:]
	}
	return out, nil
}

func TestRuntimeAndHTTPRanking(t *testing.T) {
	ctx := context.Background()
	store, err := monitoring.OpenStore(ctx, ":memory:", monitoring.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	serverID := contracts.ServerID("server-local-000001")
	if err := store.UpsertServer(ctx, contracts.Server{ID: serverID, Name: "vps-1", Role: "standalone", Platform: "linux", Architecture: "amd64", ConnectionState: "connected", FreshnessState: "fresh"}); err != nil {
		t.Fatal(err)
	}

	ips := []string{"198.51.100.10", "203.0.113.20"}
	gen := targetsGeneration(NormalizeTargets(ips))
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)

	backend := &fakeBackend{
		snaps: [][]Counter{
			{
				{IP: "198.51.100.10", Direction: Inbound, Bytes: 1000, Packets: 10, Generation: gen, ObservedAt: t0},
				{IP: "198.51.100.10", Direction: Outbound, Bytes: 500, Packets: 5, Generation: gen, ObservedAt: t0},
				{IP: "203.0.113.20", Direction: Inbound, Bytes: 4000, Packets: 20, Generation: gen, ObservedAt: t0},
				{IP: "203.0.113.20", Direction: Outbound, Bytes: 2000, Packets: 10, Generation: gen, ObservedAt: t0},
			},
			{
				{IP: "198.51.100.10", Direction: Inbound, Bytes: 2000, Packets: 20, Generation: gen, ObservedAt: t1},
				{IP: "198.51.100.10", Direction: Outbound, Bytes: 1000, Packets: 10, Generation: gen, ObservedAt: t1},
				{IP: "203.0.113.20", Direction: Inbound, Bytes: 14000, Packets: 70, Generation: gen, ObservedAt: t1},
				{IP: "203.0.113.20", Direction: Outbound, Bytes: 7000, Packets: 35, Generation: gen, ObservedAt: t1},
			},
		},
	}

	rt, err := NewRuntime(RuntimeOptions{
		Store:       store,
		ServerID:    serverID,
		Backend:     backend,
		DiscoverIPs: func() []string { return ips },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(ctx, t1); err != nil {
		t.Fatal(err)
	}

	svc := NewService(store)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+string(serverID)+"/ip-traffic", nil)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}

	var resp Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(resp.Items))
	}
	// Highest traffic IP (203.0.113.20: 21000 bytes) must be first.
	if resp.Items[0].IP != "203.0.113.20" || resp.Items[0].TotalBytes != 21000 || resp.Items[0].RxBps != 1000 || resp.Items[0].TxBps != 500 {
		t.Fatalf("unexpected top item: %+v", resp.Items[0])
	}
	if resp.Items[1].IP != "198.51.100.10" || resp.Items[1].TotalBytes != 3000 {
		t.Fatalf("unexpected second item: %+v", resp.Items[1])
	}
	if resp.TotalBytes != 24000 {
		t.Fatalf("expected TotalBytes=24000, got %d", resp.TotalBytes)
	}
	if err := rt.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if backend.removed != 1 {
		t.Fatalf("expected Remove called once, got %d", backend.removed)
	}
}
