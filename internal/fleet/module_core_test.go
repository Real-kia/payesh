package fleet

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
	"github.com/Real-kia/payesh/internal/updater"
)

func TestModuleCoreUpdateRunsTheRealRollout(t *testing.T) {
	previous := moduleCoreUpdatePoll
	moduleCoreUpdatePoll = 10 * time.Millisecond
	t.Cleanup(func() { moduleCoreUpdatePoll = previous })
	for name, outcome := range map[string]error{"succeeds": nil, "fails": errors.New("signed update rolled back")} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			store, err := monitoring.OpenStore(ctx, ":memory:", monitoring.StoreOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			var executed []string
			scheduler := updater.NewScheduler(store, updater.ExecutorFunc(func(_ context.Context, execution updater.Execution) error {
				executed = append(executed, string(execution.Target.ID)+"@"+execution.Release)
				return outcome
			}))
			service, err := NewUpdateService(store, scheduler)
			if err != nil {
				t.Fatal(err)
			}
			node := contracts.Server{ID: "node-module-core-0001", Name: "Node", Role: "node", Platform: "linux", Architecture: "amd64", ConnectionState: "connected", FreshnessState: "fresh", Version: "0.9.26", Capabilities: []string{"core-update"}}
			if err := store.EnsureServer(ctx, node); err != nil {
				t.Fatal(err)
			}
			done := scheduler.StartWorker(ctx, 10*time.Millisecond, nil)
			err = service.updateCoreAndWait(ctx, node, "0.9.29", "module-core-test-"+name)
			cancel()
			<-done
			if outcome == nil && err != nil {
				t.Fatalf("successful rollout reported %v", err)
			}
			if outcome != nil && err == nil {
				t.Fatal("failed rollout reported success")
			}
			if len(executed) != 1 || executed[0] != "node-module-core-0001@0.9.29" {
				t.Fatalf("executor ran %v", executed)
			}
		})
	}
}
