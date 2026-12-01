//go:build linux

package iptraffic

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
)

// TestLinuxNftBackendAcceptance exercises real nftables per-IP counters on a
// Linux host when PAYESH_LINUX_ACCEPTANCE=1 is set. It only manages the owned
// payesh_ip_traffic table and removes it before returning.
func TestLinuxNftBackendAcceptance(t *testing.T) {
	if os.Getenv("PAYESH_LINUX_ACCEPTANCE") != "1" {
		t.Skip("set PAYESH_LINUX_ACCEPTANCE=1 on a disposable Linux host")
	}
	if os.Geteuid() != 0 {
		t.Fatal("Linux nftables acceptance requires root")
	}
	if output, err := exec.Command("nft", "--version").CombinedOutput(); err != nil {
		t.Fatalf("nftables is unavailable: %s: %v", output, err)
	}

	ctx := context.Background()
	backend := NftBackend{}
	exists, owned, err := backend.inspectOwnership(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if exists && !owned {
		t.Skip("payesh_ip_traffic table exists without Payesh ownership marker; refusing to mutate it")
	}
	if owned {
		t.Skip("payesh_ip_traffic table is already active; skipping to avoid conflicting with a running service")
	}

	rawIPs := monitoring.LocalInterfaceAddresses()
	targets := NormalizeTargets(rawIPs)
	if len(targets) == 0 {
		t.Skip("no real non-virtual IP addresses found on host")
	}

	store, err := monitoring.OpenStore(ctx, ":memory:", monitoring.StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	serverID := contracts.ServerID("server-linux-accept01")
	if err := store.UpsertServer(ctx, contracts.Server{
		ID:              serverID,
		Name:            "linux-acceptance",
		Role:            "standalone",
		Platform:        "linux",
		Architecture:    "amd64",
		ConnectionState: "connected",
		FreshnessState:  "fresh",
	}); err != nil {
		t.Fatal(err)
	}

	rt, err := NewRuntime(RuntimeOptions{
		Store:    store,
		ServerID: serverID,
		Backend:  backend,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if stopErr := rt.Stop(context.Background()); stopErr != nil {
			t.Errorf("cleanup Stop failed: %v", stopErr)
		}
	}()

	t0 := time.Now().UTC()
	if err := rt.Tick(ctx, t0); err != nil {
		t.Fatalf("first Tick: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	t1 := time.Now().UTC()
	if err := rt.Tick(ctx, t1); err != nil {
		t.Fatalf("second Tick: %v", err)
	}

	rows, err := store.ListIPTrafficObservations(ctx, serverID)
	if err != nil {
		t.Fatal(err)
	}
	resp := BuildResponse(serverID, rows, "bytes")
	if len(resp.Items) != len(targets) {
		t.Fatalf("expected %d IP observations, got %d", len(targets), len(resp.Items))
	}
	for _, item := range resp.Items {
		t.Logf("ip=%s family=%s rx_bytes=%d tx_bytes=%d rx_bps=%.2f tx_bps=%.2f share=%.1f%%",
			item.IP, item.Family, item.RxBytes, item.TxBytes, item.RxBps, item.TxBps, item.SharePercent)
	}
}
