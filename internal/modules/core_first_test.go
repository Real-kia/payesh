package modules

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

type fakeNodeDispatcher struct {
	mu        sync.Mutex
	manifests []contracts.ModuleManifest
}

func (d *fakeNodeDispatcher) DispatchModule(_ context.Context, server contracts.Server, moduleID string, args contracts.ModuleLifecycleActionArgs, _ []byte) (contracts.ActionResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.manifests = append(d.manifests, *args.Manifest)
	installation := contracts.ModuleInstallation{ServerID: server.ID, ModuleID: moduleID, Version: args.Manifest.ModuleVersion, State: contracts.ModuleInstalledDisabled, Revision: args.Revision + 1}
	return contracts.ActionResponse{Accepted: true, Module: &installation}, nil
}

func coreFirstFixture(t *testing.T, hubCore string) (*Service, contracts.Server, *fakeNodeDispatcher) {
	t.Helper()
	service, priv, local := newTestService(t)
	dispatcher := &fakeNodeDispatcher{}
	service.Manager.Remote = dispatcher
	service.Manager.CoreVersion = hubCore
	node := contracts.Server{ID: "server-node-core-first", Name: "Node", Role: "node", Architecture: local.Architecture, Platform: "linux", Capabilities: []string{contracts.NodeModulesCapability, "nftables-counters"}, Version: "0.9.26", ConnectionState: "connected", FreshnessState: "fresh"}
	if err := service.Store.UpsertServer(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	fakeReleases(t, service, priv, "port-traffic", node.Architecture, "0.9.29")
	service.AuthorizeCoreUpdate = func(*http.Request) bool { return true }
	return service, node, dispatcher
}

func coreFirstRequest(service *Service, t *testing.T, node contracts.Server, key string, upgrade bool) (int, []byte) {
	source := PackageSource{Kind: "github", Location: "example/packages", Version: "latest"}
	result := doJSON(t, service.Handler(), http.MethodPost, "/api/v1/servers/"+string(node.ID)+"/modules/port-traffic/install", lifecycleRequest{IdempotencyKey: key, Source: &source, UpgradeCoreIfNeeded: upgrade})
	return result.Code, result.Body.Bytes()
}

func TestUpgradeCoreIfNeededUpdatesCoreThenInstalls(t *testing.T) {
	service, node, dispatcher := coreFirstFixture(t, "0.9.29")
	var updatedTo string
	service.CoreUpdater = func(ctx context.Context, server contracts.Server, release, key string) error {
		updatedTo = release
		server.Version = release
		return service.Store.UpsertServer(ctx, server)
	}
	if code, body := coreFirstRequest(service, t, node, "without-flag", false); code != http.StatusConflict {
		t.Fatalf("without the flag the request must fail with core_too_old: %d %s", code, body)
	}
	code, body := coreFirstRequest(service, t, node, "core-first", true)
	if code != http.StatusAccepted {
		t.Fatalf("want 202, got %d %s", code, body)
	}
	var job contracts.Job
	if err := json.Unmarshal(body, &job); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		current, _, err := service.Store.GetJob(context.Background(), job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.State == contracts.JobSucceeded {
			if current.Result == nil || current.Result.Module == nil || current.Result.InstalledVersion != "0.9.29" {
				t.Fatalf("unexpected job result: %+v", current.Result)
			}
			break
		}
		if current.State == contracts.JobFailed || time.Now().After(deadline) {
			t.Fatalf("job did not succeed: %+v %+v", current, current.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if updatedTo != "0.9.29" || len(dispatcher.manifests) != 1 || dispatcher.manifests[0].MinCore != "0.9.29" {
		t.Fatalf("core update %q, dispatched %+v", updatedTo, dispatcher.manifests)
	}
	if code, replay := coreFirstRequest(service, t, node, "core-first", true); code != http.StatusAccepted || !json.Valid(replay) {
		t.Fatalf("replay must return the same job: %d %s", code, replay)
	}
}

func TestUpgradeCoreIfNeededRequiresUpdatePermission(t *testing.T) {
	service, node, _ := coreFirstFixture(t, "0.9.29")
	service.CoreUpdater = func(context.Context, contracts.Server, string, string) error { t.Fatal("core update ran"); return nil }
	service.AuthorizeCoreUpdate = func(*http.Request) bool { return false }
	if code, body := coreFirstRequest(service, t, node, "forbidden", true); code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", code, body)
	}
}

func TestUpgradeCoreIfNeededRefusesWhenHubCoreIsNotEnough(t *testing.T) {
	service, node, _ := coreFirstFixture(t, "0.9.28")
	service.CoreUpdater = func(context.Context, contracts.Server, string, string) error { t.Fatal("core update ran"); return nil }
	code, body := coreFirstRequest(service, t, node, "hub-too-old", true)
	var failure contracts.Error
	if err := json.Unmarshal(body, &failure); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusConflict || failure.Code != CodeCoreTooOld || failure.Fields["hub_core"] != "0.9.28" {
		t.Fatalf("unexpected response: %d %s", code, body)
	}
}

func TestUpgradeCoreIfNeededIsIgnoredWhenCoreAlreadyFits(t *testing.T) {
	service, node, dispatcher := coreFirstFixture(t, "0.9.29")
	node.Version = "0.9.29"
	if err := service.Store.UpsertServer(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	service.AuthorizeCoreUpdate = func(*http.Request) bool { return false }
	if code, body := coreFirstRequest(service, t, node, "already-fits", true); code != http.StatusOK || len(dispatcher.manifests) != 1 {
		t.Fatalf("a compatible node must install synchronously without update rights: %d %s", code, body)
	}
}
