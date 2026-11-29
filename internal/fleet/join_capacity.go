package fleet

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

type joinCapacityError struct {
	resource string
	count    int
	limit    int
	oldest   time.Time
}

func (e *joinCapacityError) Error() string {
	return fmt.Sprintf("too many open join %s (%d open, limit %d); oldest expires at %s", e.resource, e.count, e.limit, e.oldest.Format(time.RFC3339))
}

func writeJoinCapacityError(w http.ResponseWriter, err error, now time.Time) bool {
	var capacity *joinCapacityError
	if !errors.As(err, &capacity) {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(capacity.oldest.Sub(now).Seconds())))))
	writeStorageJSON(w, http.StatusTooManyRequests, contracts.Error{
		Code: "join_" + capacity.resource + "_limit", Message: capacity.Error(), Retryable: true,
		Fields: map[string]string{
			"limit": strconv.Itoa(capacity.limit), "current_count": strconv.Itoa(capacity.count),
			"oldest_expires_at": capacity.oldest.Format(time.RFC3339Nano),
		},
	})
	return true
}

func (e *joinCapacityError) add(expiry time.Time) {
	e.count++
	if e.oldest.IsZero() || expiry.Before(e.oldest) {
		e.oldest = expiry
	}
}

func (s *InstallService) registerJoinLink(ctx context.Context, link *joinLink) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, _, err := s.Store.StorageSettings(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	capacity := &joinCapacityError{resource: "links", limit: settings.MaxOpenJoinLinks}
	for _, existing := range s.joinLinks {
		if existing.open(now) {
			capacity.add(existing.ExpiresAt)
		}
	}
	if capacity.count >= capacity.limit {
		return capacity
	}
	if s.joinLinks == nil {
		s.joinLinks = make(map[string]*joinLink)
	}
	s.joinLinks[link.ID] = link
	return nil
}

func (l *joinLink) open(now time.Time) bool {
	return !l.Revoked && l.ExpiresAt.After(now) && l.Uses < l.MaxUses
}

func (s *InstallService) openJoinScriptJobs(ctx context.Context, now time.Time) (map[string]contracts.Job, error) {
	jobs, err := s.Store.OpenEnrollmentJobs(ctx, now, false)
	if err != nil {
		return nil, err
	}
	open := make(map[string]contracts.Job, len(jobs))
	for _, job := range jobs {
		open[job.ID] = job
	}
	return open, nil
}

func (s *InstallService) removeClosedJoinScripts(now time.Time, jobs map[string]contracts.Job) {
	for key, script := range s.joinScripts {
		if job, ok := jobs[script.JobID]; !ok || job.TargetServerID != script.ServerID || !script.ExpiresAt.After(now) {
			script.close()
			delete(s.joinScripts, key)
		}
	}
}

func (s *InstallService) registerJoinScript(ctx context.Context, script *joinScript) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings, _, err := s.Store.StorageSettings(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	jobs, err := s.openJoinScriptJobs(ctx, now)
	if err != nil {
		return err
	}
	s.removeClosedJoinScripts(now, jobs)
	job, ok := jobs[script.JobID]
	if !ok || job.State != contracts.JobQueued || job.TargetServerID != script.ServerID {
		return errors.New("the enrollment for this server is missing or expired; create a new command")
	}
	capacity := &joinCapacityError{resource: "commands", limit: settings.MaxOpenJoinCommands}
	for _, existing := range s.joinScripts {
		if !existing.shared {
			capacity.add(existing.ExpiresAt)
		}
	}
	if capacity.count >= capacity.limit {
		return capacity
	}
	if s.joinScripts == nil {
		s.joinScripts = make(map[string]*joinScript)
	}
	s.joinScripts[script.ID] = script
	return nil
}

func (s *InstallService) joinScriptUsable(ctx context.Context, script *joinScript) bool {
	job, found, err := s.Store.GetJob(ctx, script.JobID)
	if err != nil || !found || job.TargetServerID != script.ServerID || (job.State != contracts.JobQueued && job.State != contracts.JobRunning) || !job.ExpiresAt.After(s.now()) {
		return false
	}
	_, found, err = s.Store.GetServer(ctx, script.ServerID)
	return err == nil && found
}
