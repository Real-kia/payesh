package modules

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

// CoreFirstJobKind is the job that updates a node's core and then installs
// a module on it, reported as one result.
const CoreFirstJobKind = "module-core-install"

const (
	coreFirstJobTTL      = 2 * time.Hour
	coreFirstReportWait  = 10 * time.Minute
	coreFirstPollEvery   = 5 * time.Second
	CodeCoreUpdateFailed = "core_update_failed"
)

// CoreUpdater runs the normal signed core update of server to release and
// returns once the update job has finished. key makes it idempotent.
type CoreUpdater func(ctx context.Context, server contracts.Server, release, key string) error

// startCoreFirst handles an install/update request with
// upgrade_core_if_needed. It returns handled=false when the request should
// run as an ordinary synchronous lifecycle action: the module already fits
// the node's core, or the target is not a remote node.
func (s *Service) startCoreFirst(w http.ResponseWriter, r *http.Request, serverID contracts.ServerID, moduleID, action string, request lifecycleRequest) bool {
	if serverID == s.Manager.LocalServerID || (action != "install" && action != "update") {
		return false
	}
	requestHash := hashCoreFirstRequest(moduleID, action, request)
	if existing, storedHash, found, err := s.Store.GetJobByOperation(r.Context(), CoreFirstJobKind, serverID, request.IdempotencyKey); err != nil {
		writeModulesError(w, http.StatusInternalServerError, "storage_error", "could not read module job history", true)
		return true
	} else if found {
		if storedHash != requestHash {
			writeModulesError(w, http.StatusConflict, "idempotency_conflict", "idempotency_key was already used for a different module request", false)
			return true
		}
		writeModulesJSON(w, http.StatusAccepted, existing)
		return true
	}
	server, found, err := s.Store.GetServer(r.Context(), serverID)
	if err != nil {
		writeModulesError(w, http.StatusInternalServerError, "storage_error", "could not read server", true)
		return true
	}
	if !found || request.Source == nil {
		// Inline packages and unknown servers take the ordinary path, which
		// reports these cases with its usual errors.
		return false
	}
	_, _, _, loadErr := s.loadPackage(r.Context(), *request.Source, server, moduleID)
	var incompatible *CoreCompatibilityError
	if !errors.As(loadErr, &incompatible) || incompatible.Code != CodeCoreTooOld {
		return false
	}
	// Only a node that actually needs a newer core requires update rights.
	if s.AuthorizeCoreUpdate == nil || s.CoreUpdater == nil {
		writeModulesError(w, http.StatusServiceUnavailable, "core_update_unavailable", "this hub cannot run core updates for module installs", false)
		return true
	}
	if !s.AuthorizeCoreUpdate(r) {
		writeModulesError(w, http.StatusForbidden, "core_update_forbidden", "upgrade_core_if_needed requires permission to run fleet core updates", false)
		return true
	}
	hubCore := s.Manager.CoreVersion
	if !plainReleasePattern.MatchString(hubCore) {
		writeModulesError(w, http.StatusConflict, "core_update_unavailable", "the hub is not running a published release, so it cannot update the node's core", false)
		return true
	}
	upgraded := server
	upgraded.Version = hubCore
	if _, _, _, err := s.loadPackage(r.Context(), *request.Source, upgraded, moduleID); err != nil {
		if errors.As(err, &incompatible) {
			fields := incompatible.Fields()
			fields["hub_core"] = hubCore
			writeModulesJSON(w, http.StatusConflict, contracts.Error{Code: incompatible.Code, Message: incompatible.Error() + "; updating the node to the hub's core " + hubCore + " would not be enough", Fields: fields})
			return true
		}
		writeModulesError(w, http.StatusBadRequest, "module_lifecycle_failed", err.Error(), false)
		return true
	}
	now := s.Manager.now()
	job, created, err := s.Store.CreateJob(r.Context(), contracts.Job{ID: newCoreFirstJobID(), Kind: CoreFirstJobKind, State: contracts.JobQueued, IdempotencyKey: request.IdempotencyKey, TargetServerID: serverID, ExpiresAt: now.Add(coreFirstJobTTL)}, requestHash, now)
	if err != nil {
		writeModulesError(w, http.StatusServiceUnavailable, "job_storage_unavailable", "could not create module job", true)
		return true
	}
	if created {
		go s.runCoreFirst(job, server, moduleID, action, request, hubCore, incompatible.RequiredCore)
	}
	writeModulesJSON(w, http.StatusAccepted, job)
	return true
}

// runCoreFirst updates the node's core to release, waits until the node
// reports it, then installs the module and records one job result.
func (s *Service) runCoreFirst(job contracts.Job, server contracts.Server, moduleID, action string, request lifecycleRequest, release, requiredCore string) {
	ctx, cancel := context.WithDeadline(context.Background(), job.ExpiresAt)
	defer cancel()
	finish := func(state contracts.JobState, jobErr *contracts.Error, result *contracts.ActionResponse) {
		current, found, err := s.Store.GetJob(context.Background(), job.ID)
		if err != nil || !found {
			return
		}
		_, _ = s.Store.TransitionJobWithResult(context.Background(), job.ID, current.Revision, state, 100, jobErr, result, s.Manager.now())
	}
	progress := func(value uint8) {
		if current, found, err := s.Store.GetJob(ctx, job.ID); err == nil && found {
			_, _ = s.Store.TransitionJob(ctx, job.ID, current.Revision, contracts.JobRunning, value, nil, s.Manager.now())
		}
	}
	progress(5)
	if err := s.CoreUpdater(ctx, server, release, "module-core-"+job.ID); err != nil {
		finish(contracts.JobFailed, &contracts.Error{Code: CodeCoreUpdateFailed, Message: fmt.Sprintf("core update to %s failed: %v", release, err), Retryable: true, Fields: map[string]string{"node_core": server.Version, "target_core": release}}, nil)
		return
	}
	progress(60)
	updated, err := s.waitForCore(ctx, server.ID, requiredCore)
	if err != nil {
		finish(contracts.JobFailed, &contracts.Error{Code: CodeCoreUpdateFailed, Message: err.Error(), Retryable: true, Fields: map[string]string{"node_core": server.Version, "target_core": release}}, nil)
		return
	}
	progress(75)
	installation, err := s.runRemoteAction(ctx, server.ID, moduleID, action, request)
	if err != nil {
		var incompatible *CoreCompatibilityError
		if errors.As(err, &incompatible) {
			finish(contracts.JobFailed, &contracts.Error{Code: incompatible.Code, Message: incompatible.Error(), Fields: incompatible.Fields()}, nil)
			return
		}
		finish(contracts.JobFailed, &contracts.Error{Code: "module_lifecycle_failed", Message: "core updated to " + updated + ", but the module install failed: " + err.Error()}, nil)
		return
	}
	finish(contracts.JobSucceeded, nil, &contracts.ActionResponse{RequestID: job.ID, Accepted: true, Revision: installation.Revision, Module: &installation, InstalledVersion: updated})
}

// waitForCore waits until the node is connected and reports a core of at
// least requiredCore, returning the version it reports.
func (s *Service) waitForCore(ctx context.Context, serverID contracts.ServerID, requiredCore string) (string, error) {
	deadline := time.Now().Add(coreFirstReportWait)
	last := ""
	for {
		server, found, err := s.Store.GetServer(ctx, serverID)
		if err == nil && found {
			last = server.Version
			if order, ok := CompareCoreVersions(server.Version, requiredCore); ok && order >= 0 && server.ConnectionState == "connected" {
				return server.Version, nil
			}
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the core update finished but the node still reports core %q, below %s", last, requiredCore)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(coreFirstPollEvery):
		}
	}
}

// RecoverCoreFirstJobs fails combined jobs a previous hub process left
// unfinished; the goroutine that ran them is gone. Retrying the same request
// with a new idempotency key starts over safely: a node already on the
// required core skips the update.
func (s *Service) RecoverCoreFirstJobs(ctx context.Context) error {
	jobs, err := s.Store.ListActiveJobsByKind(ctx, CoreFirstJobKind)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.State != contracts.JobQueued && job.State != contracts.JobRunning {
			continue
		}
		_, _ = s.Store.TransitionJob(ctx, job.ID, job.Revision, contracts.JobFailed, job.Progress, &contracts.Error{Code: "interrupted", Message: "the hub restarted before this job finished; check the node's core and module state, then retry", Retryable: true}, s.Manager.now())
	}
	return nil
}

func hashCoreFirstRequest(moduleID, action string, request lifecycleRequest) string {
	sum := sha256.Sum256([]byte(moduleID + "\x00" + hashLifecycleRequest(action, request)))
	return hex.EncodeToString(sum[:])
}

func newCoreFirstJobID() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return "module-core-" + hex.EncodeToString(raw[:])
}
