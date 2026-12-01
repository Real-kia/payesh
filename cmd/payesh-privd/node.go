package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/modules"
	"github.com/Real-kia/payesh/internal/monitoring"
	"github.com/Real-kia/payesh/internal/privd"
	"github.com/Real-kia/payesh/internal/version"
)

func runNodeHelper(ctx context.Context, config privd.Config) error {
	if os.Geteuid() != 0 {
		return errors.New("node helper must run as root")
	}
	if err := os.MkdirAll(privd.NodeStateDir, 0755); err != nil {
		return err
	}
	info, err := os.Lstat(privd.NodeStateDir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("node module state directory must be protected and root-owned")
	}
	if err := os.MkdirAll(filepath.Join(privd.NodeStateDir, "bandwidth"), 0750); err != nil {
		return err
	}
	config.ModuleRoot = filepath.Join(privd.NodeStateDir, "modules")
	config.Modules[modules.ProcessModuleID] = privd.ModuleSpec{UnitTemplate: "payesh-process-monitoring@%s.service", BinaryName: modules.ProcessModuleID}
	registry, err := modules.TrustRegistryFromEnvironment()
	if err != nil {
		return err
	}
	store, err := monitoring.OpenStore(ctx, filepath.Join(privd.NodeStateDir, "state.db"), monitoring.StoreOptions{})
	if err != nil {
		return err
	}
	defer store.Close()

	var helper *privd.Server
	config.NodeLifecycle = func(ctx context.Context, request contracts.ActionRequest, args contracts.ModuleLifecycleActionArgs, archive []byte) contracts.ActionResponse {
		fail := func(err error) contracts.ActionResponse {
			return contracts.ActionResponse{RequestID: request.RequestID, Error: &contracts.Error{Code: "module_lifecycle_failed", Message: err.Error()}}
		}
		id, err := localNodeID()
		if err != nil || id != request.TargetServerID {
			return fail(errors.New("module action target does not match local enrollment"))
		}
		record := contracts.Server{ID: id, Name: string(id), Role: "node", Platform: runtime.GOOS, Architecture: runtime.GOARCH, Version: version.Value, Capabilities: privd.NodeModuleCapabilities("/"), ConnectionState: "connected", FreshnessState: "fresh"}
		if err := store.EnsureServer(ctx, record); err != nil {
			return fail(err)
		}
		if err := store.UpdateServerHello(ctx, id, contracts.Hello{Version: record.Version, Architecture: record.Architecture, Platform: record.Platform, Capabilities: record.Capabilities}, time.Now()); err != nil {
			return fail(err)
		}
		manager := &modules.Manager{Store: store, Trust: registry, RootDir: config.ModuleRoot, LocalServerID: id, CoreVersion: version.Value, Executor: nodeModuleExecutor{helper}}
		return manager.ExecuteNodeAction(ctx, request, args, archive)
	}
	helper, err = privd.NewServer(config)
	if err != nil {
		return err
	}
	return helper.ListenAndServe(ctx)
}

type nodeModuleExecutor struct{ helper *privd.Server }

func (e nodeModuleExecutor) Invoke(ctx context.Context, invocation modules.ModuleInvocation) error {
	return e.helper.InvokeNodeModule(ctx, privd.ModuleInvocation(invocation))
}

func localNodeID() (contracts.ServerID, error) {
	// The agent can renew this file. Open only a regular file and read just
	// the bounded identity document to determine the local target.
	file, err := os.OpenFile("/var/lib/payesh/node-identity.json", syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("invalid node identity file")
	}
	var identity struct {
		ServerID contracts.ServerID `json:"ServerID"`
	}
	err = json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&identity)
	return identity.ServerID, err
}
