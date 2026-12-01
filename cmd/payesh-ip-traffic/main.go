package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/iptraffic"
	"github.com/Real-kia/payesh/internal/monitoring"
)

func main() {
	dbPath := flag.String("db", "/var/lib/payesh/payesh.db", "Payesh SQLite database")
	snapshotPath := flag.String("snapshot-file", "", "publish snapshots atomically for the node agent")
	serverID := flag.String("server-id", "", "local stable server identity")
	interval := flag.Duration("interval", iptraffic.DefaultRuntimeInterval, "reconciliation interval")
	flag.Parse()
	if strings.TrimSpace(*serverID) == "" {
		fatal("server-id is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	options := iptraffic.RuntimeOptions{
		ServerID: contracts.ServerID(strings.TrimSpace(*serverID)),
		Interval: *interval,
		OnError:  func(err error) { fmt.Fprintln(os.Stderr, "ip traffic:", err) },
	}
	if *snapshotPath != "" {
		options.Publish = func(_ context.Context, snapshot contracts.IPTrafficSnapshot) error {
			return publishSnapshot(*snapshotPath, snapshot)
		}
	} else {
		store, err := monitoring.OpenStore(ctx, *dbPath, monitoring.StoreOptions{})
		if err != nil {
			fatal(fmt.Sprintf("open store: %v", err))
		}
		defer store.Close()
		options.Store = store
	}
	runtime, err := iptraffic.NewRuntime(options)
	if err != nil {
		fatal(err.Error())
	}
	if err := runtime.Tick(ctx, time.Now().UTC()); err != nil {
		fatal(err.Error())
	}
	done := runtime.Start(ctx)
	<-ctx.Done()
	<-done
	if err := runtime.Stop(context.Background()); err != nil && !errors.Is(err, iptraffic.ErrOwnedTableMissing) {
		fatal(fmt.Sprintf("remove owned nftables table: %v", err))
	}
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, "payesh-ip-traffic:", message)
	os.Exit(1)
}

func publishSnapshot(path string, snapshot contracts.IPTrafficSnapshot) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".ip-traffic-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0640); err != nil {
		_ = file.Close()
		return err
	}
	err = json.NewEncoder(file).Encode(snapshot)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}
