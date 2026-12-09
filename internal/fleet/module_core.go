package fleet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/Real-kia/payesh/internal/auth"
	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/updater"
)

// moduleCoreUpdatePoll is a variable so tests can shorten it.
var moduleCoreUpdatePoll = 5 * time.Second

// authorizeModuleCoreUpdate applies the fleet rollout rules to a module
// install that asks to update the node's core first: an owner with
// fleet-wide access and, for API tokens, write access to updates.
func (s *UpdateService) authorizeModuleCoreUpdate(r *http.Request) bool {
	if s.Sessions == nil {
		return false
	}
	principal, ok := s.Sessions.Authenticate(r)
	if !ok || principal.Role != "owner" || principal.Permission != "edit" || len(principal.ServerIDs) > 0 {
		return false
	}
	if principal.Permissions != nil {
		return principal.Permissions[auth.TokenCategoryUpdates] == "write"
	}
	return len(principal.Actions) == 0 || slices.Contains(principal.Actions, "write")
}

// updateCoreAndWait schedules the ordinary signed core update of one server
// and waits for the rollout to finish.
func (s *UpdateService) updateCoreAndWait(ctx context.Context, server contracts.Server, release, key string) error {
	plan := updater.Plan{Release: release, IdempotencyKey: key, Targets: []updater.Target{{Server: server, Compatible: true}}, ExpiresAt: s.now().Add(defaultUpdateAuthorizationTTL), DefaultExpiry: true}
	job, err := s.Scheduler.ScheduleUpdate(ctx, plan)
	if err != nil {
		return fmt.Errorf("schedule core update: %w", err)
	}
	for {
		current, found, err := s.Store.GetJob(ctx, job.ID)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("core update job disappeared")
		}
		switch current.State {
		case contracts.JobSucceeded:
			return nil
		case contracts.JobFailed, contracts.JobCancelled, contracts.JobSkipped, contracts.JobRecoveryRequired, contracts.JobPaused:
			// A paused single-target rollout needs the owner; the module job
			// reports it rather than waiting until its deadline.
			if current.Error != nil {
				return fmt.Errorf("core update %s: %s", current.State, current.Error.Message)
			}
			return fmt.Errorf("core update %s", current.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(moduleCoreUpdatePoll):
		}
	}
}
