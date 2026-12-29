package monitoring

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

var (
	ErrJobNotFound            = errors.New("job_not_found")
	ErrJobRevisionConflict    = errors.New("job_revision_conflict")
	ErrJobNotCancellable      = errors.New("job_not_cancellable")
	ErrJobIdempotencyConflict = errors.New("job_idempotency_conflict")
	ErrEnrollmentJobInvalid   = errors.New("enrollment_job_invalid")
	ErrEnrollmentJobExpired   = errors.New("enrollment_job_expired")
	ErrJobLeaseLost           = errors.New("job_lease_lost")
	ErrActionJobNotFound      = errors.New("action_job_not_found")
)

// MaxDurableJobs bounds jobs that have not finished. Finished jobs do not count:
// they are history, and Prune removes them after JobHistoryAge.
const MaxDurableJobs = 10000

// JobHistoryAge is how long a finished job stays readable and replayable.
const JobHistoryAge = 48 * time.Hour

// ErrJobLimit means too many unfinished jobs exist. It is separate from
// ErrStoragePressure because freeing disk space does not help.
var ErrJobLimit = errors.New("too many unfinished jobs; wait for some to finish or cancel them")

// finishedJobStates are safe to forget. recovery-required is excluded because
// it still needs an operator.
const finishedJobStates = `('succeeded','failed','cancelled','skipped')`

// CreateJob durably creates a bounded job. A retry with the same operation
// identity returns the original row; reuse for different input fails closed.
func (s *Store) CreateJob(ctx context.Context, job contracts.Job, requestHash string, now time.Time) (contracts.Job, bool, error) {
	return s.CreateJobGroup(ctx, job, requestHash, nil, now)
}

type JobRegistration struct {
	Job         contracts.Job
	RequestHash string
}

// CreateJobGroup publishes a parent and its targets in one transaction.
func (s *Store) CreateJobGroup(ctx context.Context, job contracts.Job, requestHash string, children []JobRegistration, now time.Time) (contracts.Job, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contracts.Job{}, false, err
	}
	defer tx.Rollback()
	if job.Kind == "enrollment" {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM servers WHERE id=?`, job.TargetServerID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return contracts.Job{}, false, ErrEnrollmentJobInvalid
			}
			return contracts.Job{}, false, err
		}
		if s.isDeleting(string(job.TargetServerID)) {
			return contracts.Job{}, false, ErrEnrollmentJobInvalid
		}
	}
	parent, created, err := createJobTx(ctx, tx, job, requestHash, now)
	if err != nil {
		return contracts.Job{}, false, err
	}
	if created {
		for _, child := range children {
			if _, _, err := createJobTx(ctx, tx, child.Job, child.RequestHash, now); err != nil {
				return contracts.Job{}, false, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return contracts.Job{}, false, err
	}
	return parent, created, nil
}

func createJobTx(ctx context.Context, tx *sql.Tx, job contracts.Job, requestHash string, now time.Time) (contracts.Job, bool, error) {
	if err := validateJob(job, requestHash, now); err != nil {
		return contracts.Job{}, false, err
	}
	existing, found, err := getJobByOperationTx(ctx, tx, job.Kind, job.TargetServerID, job.IdempotencyKey)
	if err != nil {
		return contracts.Job{}, false, err
	}
	if found {
		var storedHash string
		if err := tx.QueryRowContext(ctx, `SELECT request_hash FROM jobs WHERE id=?`, existing.ID).Scan(&storedHash); err != nil {
			return contracts.Job{}, false, err
		}
		if storedHash != requestHash {
			return contracts.Job{}, false, ErrJobIdempotencyConflict
		}
		return existing, false, nil
	}
	if job.TargetServerID != "" {
		if err := requireServerCommandAuthorityTx(ctx, tx, job.TargetServerID); err != nil {
			return contracts.Job{}, false, err
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE state NOT IN `+finishedJobStates).Scan(&count); err != nil {
		return contracts.Job{}, false, err
	}
	if count >= MaxDurableJobs {
		return contracts.Job{}, false, ErrJobLimit
	}
	errorJSON, err := marshalJobError(job.Error)
	if err != nil {
		return contracts.Job{}, false, err
	}
	actionJSON, err := marshalAction(job.Action)
	if err != nil {
		return contracts.Job{}, false, err
	}
	resultJSON, err := marshalActionResult(job.Result)
	if err != nil {
		return contracts.Job{}, false, err
	}
	stamp := FormatPersistedTime(now)
	_, err = tx.ExecContext(ctx, `INSERT INTO jobs(id,kind,state,revision,idempotency_key,request_hash,target_server_id,expires_at,cancel_requested,progress,error_json,action_json,result_json,lease_token,lease_expires_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		job.ID, job.Kind, string(job.State), strconv.FormatUint(job.Revision, 10), job.IdempotencyKey, requestHash, nullableServerID(job.TargetServerID), FormatPersistedTime(job.ExpiresAt), jobBoolInt(job.CancelRequested), job.Progress, errorJSON, actionJSON, resultJSON, nil, nil, stamp, stamp)
	if err != nil {
		return contracts.Job{}, false, fmt.Errorf("insert job: %w", err)
	}
	job.UpdatedAt = now.UTC()
	return job, true, nil
}

func (s *Store) GetJob(ctx context.Context, id string) (contracts.Job, bool, error) {
	if !validJobText(id) {
		return contracts.Job{}, false, nil
	}
	return scanJob(s.db.QueryRowContext(ctx, jobSelect+` WHERE id=?`, id))
}

// ListJobsByKind returns the bounded durable history for one job kind. It is
// intentionally a read-only primitive: workers must still claim work with a
// revision compare-and-swap before doing anything external.
func (s *Store) ListJobsByKind(ctx context.Context, kind string) ([]contracts.Job, error) {
	if !validJobText(kind) {
		return nil, errors.New("invalid job kind")
	}
	return s.queryJobs(ctx, jobSelect+` WHERE kind=? ORDER BY created_at,id LIMIT ?`, kind, MaxDurableJobs)
}

// ListActiveJobsByKind returns the jobs of one kind that a worker can still
// advance. Workers use it instead of ListJobsByKind so finished history can
// never push newer work past the row limit.
func (s *Store) ListActiveJobsByKind(ctx context.Context, kind string) ([]contracts.Job, error) {
	if !validJobText(kind) {
		return nil, errors.New("invalid job kind")
	}
	return s.queryJobs(ctx, jobSelect+` WHERE kind=? AND state IN ('queued','running','paused','cancelling') ORDER BY created_at,id LIMIT ?`, kind, MaxDurableJobs)
}

// pruneFinishedJobs removes jobs that finished more than JobHistoryAge ago and
// whose authorization window has closed, so an idempotent retry cannot repeat
// one. An update rollout is removed only when the parent and every target
// qualify; its targets and their node actions follow the parent.
func (s *Store) pruneFinishedJobs(ctx context.Context, now time.Time) (int64, error) {
	cutoff := FormatPersistedTime(now.Add(-JobHistoryAge))
	stamp := FormatPersistedTime(now)
	const old = `(state IN ` + finishedJobStates + ` AND updated_at<? AND expires_at<?)`
	// Nodes are never handed an expired action, so one left unfinished is dead.
	const oldAction = `(` + old + ` OR (state IN ('queued','running','cancelling') AND expires_at<?))`
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var removed int64
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`DELETE FROM jobs WHERE kind NOT IN ('action','module-action','update','update-node','core-update-action') AND ` + old, []any{cutoff, stamp}},
		{`DELETE FROM jobs WHERE kind='action' AND ` + oldAction, []any{cutoff, stamp, cutoff}},
		{`DELETE FROM jobs WHERE kind='update' AND ` + old + ` AND id NOT IN (
			SELECT COALESCE(json_extract(action_json,'$.arguments.parent_job_id'),'') FROM jobs WHERE kind='update-node' AND NOT ` + old + `)`, []any{cutoff, stamp, cutoff, stamp}},
		{`DELETE FROM jobs WHERE kind='update-node' AND ` + old + ` AND NOT EXISTS (
			SELECT 1 FROM jobs parent WHERE parent.id=json_extract(jobs.action_json,'$.arguments.parent_job_id'))`, []any{cutoff, stamp}},
		{`DELETE FROM jobs WHERE kind='core-update-action' AND ` + oldAction + ` AND NOT EXISTS (
			SELECT 1 FROM jobs child WHERE child.id=json_extract(jobs.action_json,'$.arguments.job_id'))`, []any{cutoff, stamp, cutoff}},
	} {
		result, err := tx.ExecContext(ctx, step.query, step.args...)
		if err != nil {
			return 0, fmt.Errorf("prune finished jobs: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		removed += count
	}
	return removed, tx.Commit()
}

// ListUpdateTargets loads only a rollout's children in durable execution order.
func (s *Store) ListUpdateTargets(ctx context.Context, parentID string) ([]contracts.Job, error) {
	if !validJobText(parentID) {
		return nil, errors.New("invalid rollout job ID")
	}
	return s.queryJobs(ctx, jobSelect+` WHERE kind='update-node' AND idempotency_key>=? AND idempotency_key<? ORDER BY id`, parentID+":", parentID+";")
}

func (s *Store) queryJobs(ctx context.Context, query string, args ...any) ([]contracts.Job, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := make([]contracts.Job, 0)
	for rows.Next() {
		job, found, scanErr := scanJob(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		if found {
			jobs = append(jobs, job)
		}
	}
	return jobs, rows.Err()
}

// ListActiveJobsForServer identifies durable work that must be serialized
// against an update. The update worker uses this instead of an in-memory lock,
// so a second process and a restarted process observe the same exclusion.
func (s *Store) ListActiveJobsForServer(ctx context.Context, serverID contracts.ServerID, excludeID string) ([]contracts.Job, error) {
	if !validStoreServerID(serverID) || (excludeID != "" && !validJobText(excludeID)) {
		return nil, errors.New("invalid active job query")
	}
	query := jobSelect + ` WHERE target_server_id=? AND state IN (?,?,?,?)`
	args := []any{string(serverID), string(contracts.JobQueued), string(contracts.JobRunning), string(contracts.JobCancelling), string(contracts.JobRecoveryRequired)}
	if excludeID != "" {
		query += ` AND id<>?`
		args = append(args, excludeID)
	}
	query += ` ORDER BY created_at,id LIMIT 256`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := make([]contracts.Job, 0)
	for rows.Next() {
		job, found, scanErr := scanJob(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		if found {
			jobs = append(jobs, job)
		}
	}
	return jobs, rows.Err()
}

// GetJobByOperation returns the durable job and its request hash for an
// idempotent producer preflight. The hash is never part of the API response;
// callers use it only to distinguish replay from key reuse.
func (s *Store) GetJobByOperation(ctx context.Context, kind string, serverID contracts.ServerID, idempotencyKey string) (contracts.Job, string, bool, error) {
	if !validJobText(kind) || !validJobText(idempotencyKey) || (!validStoreServerID(serverID) && serverID != "") {
		return contracts.Job{}, "", false, errors.New("invalid job operation identity")
	}
	var requestHash string
	job, found, err := scanJob(s.db.QueryRowContext(ctx, jobSelect+` WHERE kind=? AND target_server_id=? AND idempotency_key=?`, kind, string(serverID), idempotencyKey))
	if err != nil || !found {
		return job, "", found, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT request_hash FROM jobs WHERE id=?`, job.ID).Scan(&requestHash); err != nil {
		return contracts.Job{}, "", false, err
	}
	return job, requestHash, true, nil
}

// ClaimEnrollmentJob atomically moves one queued enrollment job to running.
// The pairing token is intentionally absent: the node presents it out of
// band to the transport consumer, while this durable boundary only stores
// bounded state and CAS revisions.
func (s *Store) ClaimEnrollmentJob(ctx context.Context, jobID string, serverID contracts.ServerID, expectedRevision uint64, now time.Time) (contracts.Job, error) {
	if !validJobText(jobID) || !validStoreServerID(serverID) || now.IsZero() || expectedRevision == ^uint64(0) {
		return contracts.Job{}, ErrEnrollmentJobInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contracts.Job{}, err
	}
	defer tx.Rollback()
	job, found, err := scanJob(tx.QueryRowContext(ctx, jobSelect+` WHERE id=?`, jobID))
	if err != nil {
		return contracts.Job{}, err
	}
	if !found {
		return contracts.Job{}, ErrJobNotFound
	}
	if job.Kind != "enrollment" || job.TargetServerID != serverID || job.Revision != expectedRevision || job.State != contracts.JobQueued || s.isDeleting(string(serverID)) {
		return contracts.Job{}, ErrEnrollmentJobInvalid
	}
	if err := requireServerCommandAuthorityTx(ctx, tx, serverID); err != nil {
		return contracts.Job{}, err
	}
	if !job.ExpiresAt.After(now) {
		return contracts.Job{}, ErrEnrollmentJobExpired
	}
	nextRevision := expectedRevision + 1
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,revision=?,progress=?,updated_at=? WHERE id=? AND revision=? AND kind=? AND target_server_id=?`, string(contracts.JobRunning), strconv.FormatUint(nextRevision, 10), 5, FormatPersistedTime(now), jobID, strconv.FormatUint(expectedRevision, 10), "enrollment", string(serverID))
	if err != nil {
		return contracts.Job{}, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return contracts.Job{}, ErrJobRevisionConflict
	}
	if err := tx.Commit(); err != nil {
		return contracts.Job{}, err
	}
	job.State, job.Revision, job.Progress = contracts.JobRunning, nextRevision, 5
	job.CancelRequested = false
	return job, nil
}

// TransitionJob performs the worker-side compare-and-swap state update.
func (s *Store) TransitionJob(ctx context.Context, id string, expectedRevision uint64, state contracts.JobState, progress uint8, jobError *contracts.Error, now time.Time) (contracts.Job, error) {
	return s.transitionJob(ctx, id, expectedRevision, state, progress, jobError, nil, now)
}

// TransitionJobWithResult is TransitionJob that also records the job result.
func (s *Store) TransitionJobWithResult(ctx context.Context, id string, expectedRevision uint64, state contracts.JobState, progress uint8, jobError *contracts.Error, jobResult *contracts.ActionResponse, now time.Time) (contracts.Job, error) {
	resultJSON, err := marshalActionResult(jobResult)
	if err != nil {
		return contracts.Job{}, err
	}
	job, err := s.transitionJob(ctx, id, expectedRevision, state, progress, jobError, nil, now)
	if err != nil {
		return job, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET result_json=? WHERE id=? AND revision=?`, resultJSON, id, strconv.FormatUint(job.Revision, 10)); err != nil {
		return job, err
	}
	job.Result = jobResult
	return job, nil
}

func (s *Store) TransitionRolloutJob(ctx context.Context, job contracts.Job, state contracts.JobState, progress uint8, reason *contracts.Error, now time.Time) (contracts.Job, error) {
	if job.Kind != "update" || job.Action == nil || !job.ExpiresAt.After(now) ||
		!(job.State == contracts.JobRunning && state == contracts.JobPaused || job.State == contracts.JobPaused && state == contracts.JobRunning) {
		return contracts.Job{}, ErrJobRevisionConflict
	}
	return s.transitionJob(ctx, job.ID, job.Revision, state, progress, reason, job.Action, now)
}

func (s *Store) transitionJob(ctx context.Context, id string, expectedRevision uint64, state contracts.JobState, progress uint8, jobError *contracts.Error, action *contracts.ActionRequest, now time.Time) (contracts.Job, error) {
	if !validJobText(id) || !validJobState(state) || progress > 100 || now.IsZero() {
		return contracts.Job{}, errors.New("invalid job transition")
	}
	errorJSON, err := marshalJobError(jobError)
	if err != nil {
		return contracts.Job{}, err
	}
	actionJSON, err := marshalAction(action)
	if err != nil {
		return contracts.Job{}, err
	}
	next := expectedRevision + 1
	result, err := s.db.ExecContext(ctx, `UPDATE jobs SET state=?,revision=?,progress=?,error_json=?,updated_at=?,action_json=COALESCE(?,action_json) WHERE id=? AND revision=?`, string(state), strconv.FormatUint(next, 10), progress, errorJSON, FormatPersistedTime(now), actionJSON, id, strconv.FormatUint(expectedRevision, 10))
	if err != nil {
		return contracts.Job{}, err
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		if _, found, getErr := s.GetJob(ctx, id); getErr != nil {
			return contracts.Job{}, getErr
		} else if !found {
			return contracts.Job{}, ErrJobNotFound
		}
		return contracts.Job{}, ErrJobRevisionConflict
	}
	job, _, err := s.GetJob(ctx, id)
	return job, err
}

// ClaimUpdateTarget serializes active rollouts on a server. Queued targets
// from other rollouts do not reserve the server while waiting for their turn.
func (s *Store) ClaimUpdateTarget(ctx context.Context, parent, child contracts.Job, coreActionID string, now time.Time) (contracts.Job, error) {
	stamp := FormatPersistedTime(now)
	result, err := s.db.ExecContext(ctx, `UPDATE jobs AS child SET state='running',revision=?,error_json=NULL,updated_at=?
		WHERE id=? AND revision=? AND state IN ('queued','running') AND child.cancel_requested=0 AND child.expires_at>?
		  AND EXISTS (SELECT 1 FROM jobs parent WHERE parent.id=? AND parent.kind='update' AND parent.state='running' AND parent.cancel_requested=0 AND parent.expires_at>?)
		  AND NOT EXISTS (
		    SELECT 1 FROM jobs other WHERE other.target_server_id=child.target_server_id AND other.id<>child.id
		      AND (other.state IN ('running','cancelling','recovery-required') OR (other.state='queued' AND other.kind<>'update-node'))
		      AND NOT (other.id=? AND other.kind='core-update-action' AND json_extract(other.action_json,'$.action') IS 'core.update')
		  )`,
		strconv.FormatUint(child.Revision+1, 10), stamp, child.ID, strconv.FormatUint(child.Revision, 10), stamp,
		parent.ID, stamp, coreActionID)
	if err != nil {
		return contracts.Job{}, err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return contracts.Job{}, ErrJobRevisionConflict
	}
	child.State, child.Revision, child.UpdatedAt, child.Error = contracts.JobRunning, child.Revision+1, now, nil
	return child, nil
}

// RequestJobCancellation records an idempotent cancellation result and uses
// the job revision as a compare-and-swap guard.
func (s *Store) RequestJobCancellation(ctx context.Context, id, idempotencyKey string, expectedRevision uint64, now time.Time) (contracts.Job, error) {
	if !validJobText(id) || !validJobText(idempotencyKey) || now.IsZero() {
		return contracts.Job{}, errors.New("invalid cancellation request")
	}
	hashBytes := sha256.Sum256([]byte(strconv.FormatUint(expectedRevision, 10)))
	requestHash := hex.EncodeToString(hashBytes[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contracts.Job{}, err
	}
	defer tx.Rollback()
	var storedHash, resultJSON string
	err = tx.QueryRowContext(ctx, `SELECT request_hash,result_json FROM job_cancellation_requests WHERE job_id=? AND idempotency_key=?`, id, idempotencyKey).Scan(&storedHash, &resultJSON)
	if err == nil {
		if storedHash != requestHash {
			return contracts.Job{}, ErrJobIdempotencyConflict
		}
		var job contracts.Job
		if err := json.Unmarshal([]byte(resultJSON), &job); err != nil {
			return contracts.Job{}, fmt.Errorf("decode cancellation result: %w", err)
		}
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return contracts.Job{}, err
	}
	job, found, err := scanJob(tx.QueryRowContext(ctx, jobSelect+` WHERE id=?`, id))
	if err != nil {
		return contracts.Job{}, err
	}
	if !found {
		return contracts.Job{}, ErrJobNotFound
	}
	if job.Revision != expectedRevision {
		return contracts.Job{}, ErrJobRevisionConflict
	}
	if terminalJobState(job.State) {
		return contracts.Job{}, ErrJobNotCancellable
	}
	job.Revision++
	job.CancelRequested = true
	if job.State == contracts.JobQueued {
		job.State = contracts.JobCancelled
		job.Progress = 100
	} else {
		job.State = contracts.JobCancelling
	}
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,revision=?,cancel_requested=1,progress=?,updated_at=? WHERE id=? AND revision=?`, string(job.State), strconv.FormatUint(job.Revision, 10), job.Progress, FormatPersistedTime(now), id, strconv.FormatUint(expectedRevision, 10))
	if err != nil {
		return contracts.Job{}, err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return contracts.Job{}, ErrJobRevisionConflict
	}
	// Atomically block queued or leased derivative activation before the
	// cancellation is visible. The transport dispatcher cannot race a later
	// scheduler tick and send new work for this cancelled rollout.
	if job.Kind == "update" || job.Kind == "update-node" {
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested=1,state=CASE WHEN state=? THEN ? ELSE ? END,revision=CAST(CAST(revision AS INTEGER)+1 AS TEXT),updated_at=? WHERE kind='core-update-action' AND state IN (?,?) AND json_extract(action_json,'$.arguments.job_id') IN (SELECT id FROM jobs WHERE id=? OR (kind='update-node' AND json_extract(action_json,'$.arguments.parent_job_id')=?))`, string(contracts.JobQueued), string(contracts.JobCancelled), string(contracts.JobCancelling), FormatPersistedTime(now), string(contracts.JobQueued), string(contracts.JobRunning), job.ID, job.ID)
		if err != nil {
			return contracts.Job{}, err
		}
	}
	if job.Kind == "update" && job.State == contracts.JobCancelled {
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET state=?,cancel_requested=1,progress=100,revision=CAST(CAST(revision AS INTEGER)+1 AS TEXT),updated_at=? WHERE kind='update-node' AND state=? AND idempotency_key>=? AND idempotency_key<?`,
			string(contracts.JobCancelled), FormatPersistedTime(now), string(contracts.JobQueued), job.ID+":", job.ID+";")
		if err != nil {
			return contracts.Job{}, err
		}
	}
	encoded, err := json.Marshal(job)
	if err != nil {
		return contracts.Job{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_cancellation_requests(job_id,idempotency_key,request_hash,result_json,created_at) VALUES(?,?,?,?,?)`, id, idempotencyKey, requestHash, string(encoded), FormatPersistedTime(now)); err != nil {
		return contracts.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.Job{}, err
	}
	return job, nil
}

const jobSelect = `SELECT id,kind,state,revision,idempotency_key,target_server_id,expires_at,cancel_requested,progress,error_json,action_json,result_json,updated_at FROM jobs`

type rowScanner interface{ Scan(...any) error }

func scanJob(row rowScanner) (contracts.Job, bool, error) {
	var job contracts.Job
	var state, revision, expiresAt, updatedAt string
	var target sql.NullString
	var cancel int
	var errorJSON, actionJSON, resultJSON sql.NullString
	err := row.Scan(&job.ID, &job.Kind, &state, &revision, &job.IdempotencyKey, &target, &expiresAt, &cancel, &job.Progress, &errorJSON, &actionJSON, &resultJSON, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return contracts.Job{}, false, nil
	}
	if err != nil {
		return contracts.Job{}, false, err
	}
	job.State = contracts.JobState(state)
	job.TargetServerID = contracts.ServerID(target.String)
	job.CancelRequested = cancel != 0
	job.Revision, err = strconv.ParseUint(revision, 10, 64)
	if err == nil {
		job.ExpiresAt, err = time.Parse(persistedTimeLayout, expiresAt)
	}
	if err == nil {
		job.UpdatedAt, err = time.Parse(persistedTimeLayout, updatedAt)
	}
	if err == nil && errorJSON.Valid {
		job.Error = &contracts.Error{}
		err = json.Unmarshal([]byte(errorJSON.String), job.Error)
	}
	if err == nil && actionJSON.Valid && actionJSON.String != "" {
		job.Action = &contracts.ActionRequest{}
		err = json.Unmarshal([]byte(actionJSON.String), job.Action)
		if err == nil {
			err = job.Action.Validate(time.Unix(0, 0).UTC())
		}
	}
	if err == nil && resultJSON.Valid && resultJSON.String != "" {
		job.Result = &contracts.ActionResponse{}
		err = json.Unmarshal([]byte(resultJSON.String), job.Result)
	}
	if err != nil || !validJobState(job.State) || job.Progress > 100 {
		return contracts.Job{}, false, errors.New("invalid persisted job")
	}
	return job, true, nil
}

func getJobByOperationTx(ctx context.Context, tx *sql.Tx, kind string, serverID contracts.ServerID, key string) (contracts.Job, bool, error) {
	return scanJob(tx.QueryRowContext(ctx, jobSelect+` WHERE kind=? AND target_server_id=? AND idempotency_key=?`, kind, string(serverID), key))
}

func validateJob(job contracts.Job, requestHash string, now time.Time) error {
	if !validJobText(job.ID) || !validJobText(job.Kind) || !validJobText(job.IdempotencyKey) || requestHash == "" || len(requestHash) > 128 || !validJobState(job.State) || job.Revision == ^uint64(0) || job.Progress > 100 || now.IsZero() || !job.ExpiresAt.After(now) || (!validStoreServerID(job.TargetServerID) && job.TargetServerID != "") {
		return errors.New("invalid job")
	}
	return nil
}

func validJobText(value string) bool { return value != "" && len(value) <= 128 }
func validJobState(state contracts.JobState) bool {
	switch state {
	case contracts.JobQueued, contracts.JobRunning, contracts.JobPaused, contracts.JobSkipped, contracts.JobCancelling, contracts.JobSucceeded, contracts.JobFailed, contracts.JobCancelled, contracts.JobRecoveryRequired:
		return true
	default:
		return false
	}
}
func terminalJobState(state contracts.JobState) bool {
	return state == contracts.JobSkipped || state == contracts.JobSucceeded || state == contracts.JobFailed || state == contracts.JobCancelled || state == contracts.JobRecoveryRequired
}
func nullableServerID(id contracts.ServerID) any {
	return string(id)
}
func jobBoolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
func marshalJobError(jobError *contracts.Error) (any, error) {
	if jobError == nil {
		return nil, nil
	}
	data, err := json.Marshal(jobError)
	if err != nil {
		return nil, err
	}
	if len(data) > contracts.MaxEnvelopeBytes {
		return nil, errors.New("job error exceeds bound")
	}
	return string(data), nil
}

func marshalAction(action *contracts.ActionRequest) (any, error) {
	if action == nil {
		return nil, nil
	}
	if err := action.Validate(time.Unix(0, 0).UTC()); err != nil {
		return nil, err
	}
	data, err := json.Marshal(action)
	if err != nil {
		return nil, err
	}
	if len(data) > contracts.MaxEnvelopeBytes {
		return nil, errors.New("job action exceeds bound")
	}
	return string(data), nil
}

func marshalActionResult(result *contracts.ActionResponse) (any, error) {
	if result == nil {
		return nil, nil
	}
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(data) > contracts.MaxEnvelopeBytes {
		return nil, errors.New("job result exceeds bound")
	}
	return string(data), nil
}

// JobLease is the short-lived delivery ownership held by one authenticated
// node connection. The token is never exposed through the browser job API.
type JobLease struct {
	Job       contracts.Job
	Action    contracts.ActionRequest
	Token     string
	ExpiresAt time.Time
}

// LeaseNextActionJob atomically claims the oldest queued action for a node.
// An expired running lease is reclaimable after disconnect; the action's
// idempotency key lets a node safely return the same result on redelivery.
func (s *Store) LeaseNextActionJob(ctx context.Context, serverID contracts.ServerID, now time.Time, leaseTTL time.Duration) (JobLease, bool, error) {
	if !validStoreServerID(serverID) || now.IsZero() || leaseTTL <= 0 || leaseTTL > 24*time.Hour {
		return JobLease{}, false, errors.New("invalid action lease request")
	}
	// Every connected node polls here. Almost always nothing is waiting, so
	// answer that from the read pool instead of taking the write lock. The
	// check is a superset of the claim query below. One EXISTS per state lets
	// each seek jobs_target_state on both columns; finished jobs are kept for days, so
	// matching the server alone would walk all of its history.
	var candidate int
	if err := s.readDB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE target_server_id=? AND state=? AND kind<>'update-node' AND action_json IS NOT NULL AND expires_at>? AND cancel_requested=0)
		OR EXISTS(SELECT 1 FROM jobs WHERE target_server_id=? AND state=? AND kind<>'update-node' AND action_json IS NOT NULL AND expires_at>? AND cancel_requested=0 AND lease_expires_at IS NOT NULL AND lease_expires_at<=?)`,
		string(serverID), string(contracts.JobQueued), FormatPersistedTime(now),
		string(serverID), string(contracts.JobRunning), FormatPersistedTime(now), FormatPersistedTime(now)).Scan(&candidate); err != nil {
		return JobLease{}, false, err
	}
	if candidate == 0 {
		return JobLease{}, false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JobLease{}, false, err
	}
	defer tx.Rollback()
	if err := requireServerCommandAuthorityTx(ctx, tx, serverID); err != nil {
		return JobLease{}, false, err
	}
	// Recheck rollout authorization while claiming delivery. A producer may
	// persist a derivative after a concurrent cancellation transaction has
	// already cascaded to existing derivatives; such new intent is never leased.
	// The guard also applies to expired-lease redelivery and fails closed for
	// orphaned, mismatched or revoked core actions. Ordinary module actions
	// do not acquire arbitrary dependencies on other jobs.
	row := tx.QueryRowContext(ctx, jobSelect+` WHERE target_server_id=? AND kind<> 'update-node' AND action_json IS NOT NULL AND expires_at>? AND cancel_requested=0 AND (state=? OR (state=? AND lease_expires_at IS NOT NULL AND lease_expires_at<=?))
	AND (
	 (kind<>'core-update-action' AND json_extract(action_json,'$.action')<>'core.update')
	 OR (kind='core-update-action' AND json_extract(action_json,'$.action')='core.update' AND EXISTS (
	  SELECT 1 FROM jobs child JOIN jobs parent ON parent.id=json_extract(child.action_json,'$.arguments.parent_job_id')
	  JOIN servers node ON node.id=child.target_server_id
	  WHERE child.id=json_extract(jobs.action_json,'$.arguments.job_id')
	   AND child.kind='update-node' AND parent.kind='update'
	   AND child.target_server_id=jobs.target_server_id
	   AND json_extract(child.action_json,'$.arguments.release')=json_extract(jobs.action_json,'$.arguments.release')
	   AND child.state='running' AND parent.state IN ('queued','running')
	   AND child.cancel_requested=0 AND parent.cancel_requested=0
	   AND child.expires_at>? AND parent.expires_at>?
	   AND node.connection_state<>'revoked'
	   AND COALESCE(json_extract(parent.action_json,'$.arguments.window_start')<=?,1)
	   AND COALESCE(json_extract(parent.action_json,'$.arguments.window_end')>?,1)
	 ))
	) ORDER BY created_at,id LIMIT 1`, string(serverID), FormatPersistedTime(now), string(contracts.JobQueued), string(contracts.JobRunning), FormatPersistedTime(now), FormatPersistedTime(now), FormatPersistedTime(now), FormatPersistedTime(now), FormatPersistedTime(now))
	job, found, err := scanJob(row)
	if err != nil || !found {
		return JobLease{}, found, err
	}
	if job.Action == nil {
		return JobLease{}, false, errors.New("persisted action job has no action")
	}
	token, err := newLeaseToken()
	if err != nil {
		return JobLease{}, false, err
	}
	leaseExpires := now.Add(leaseTTL).UTC()
	nextRevision := job.Revision + 1
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,revision=?,lease_token=?,lease_expires_at=?,updated_at=? WHERE id=? AND revision=? AND (state=? OR (state=? AND lease_expires_at IS NOT NULL AND lease_expires_at<=?))`, string(contracts.JobRunning), strconv.FormatUint(nextRevision, 10), token, FormatPersistedTime(leaseExpires), FormatPersistedTime(now), job.ID, strconv.FormatUint(job.Revision, 10), string(contracts.JobQueued), string(contracts.JobRunning), FormatPersistedTime(now))
	if err != nil {
		return JobLease{}, false, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return JobLease{}, false, ErrJobRevisionConflict
	}
	if err := tx.Commit(); err != nil {
		return JobLease{}, false, err
	}
	job.State, job.Revision = contracts.JobRunning, nextRevision
	return JobLease{Job: job, Action: *job.Action, Token: token, ExpiresAt: leaseExpires}, true, nil
}

// CompleteActionJob commits the node result only while the delivery lease is
// still owned by the caller. Replaying a completed result returns the durable
// original job, making lost response ACKs safe across reconnects.
func (s *Store) CompleteActionJob(ctx context.Context, jobID, leaseToken string, response contracts.ActionResponse, now time.Time) (contracts.Job, error) {
	if !validJobText(jobID) || leaseToken == "" || now.IsZero() || response.RequestID == "" {
		return contracts.Job{}, errors.New("invalid action completion")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contracts.Job{}, err
	}
	defer tx.Rollback()
	job, found, err := scanJob(tx.QueryRowContext(ctx, jobSelect+` WHERE id=?`, jobID))
	if err != nil {
		return contracts.Job{}, err
	}
	if !found {
		return contracts.Job{}, ErrJobNotFound
	}
	if job.Result != nil {
		return job, nil
	}
	if job.TargetServerID != "" {
		if err := requireServerCommandAuthorityTx(ctx, tx, job.TargetServerID); err != nil {
			return contracts.Job{}, err
		}
	}
	if job.Action == nil || job.Action.RequestID != response.RequestID {
		return contracts.Job{}, errors.New("action response request mismatch")
	}
	var storedLease string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(lease_token,'') FROM jobs WHERE id=?`, jobID).Scan(&storedLease); err != nil {
		return contracts.Job{}, err
	}
	if storedLease != leaseToken {
		return contracts.Job{}, ErrJobLeaseLost
	}
	if job.Action.Action == contracts.ModuleLifecycleAction {
		if err := recordRemoteModuleResultTx(ctx, tx, *job.Action, &response, now); err != nil {
			return contracts.Job{}, err
		}
	}
	resultJSON, err := marshalActionResult(&response)
	if err != nil {
		return contracts.Job{}, err
	}
	nextState := contracts.JobFailed
	progress := uint8(100)
	if response.Accepted {
		nextState = contracts.JobSucceeded
	}
	nextRevision := job.Revision + 1
	var errorJSON any
	if response.Error != nil {
		errorJSON, err = marshalJobError(response.Error)
		if err != nil {
			return contracts.Job{}, err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,revision=?,progress=?,error_json=?,result_json=?,lease_token=NULL,lease_expires_at=NULL,updated_at=? WHERE id=? AND revision=? AND lease_token=?`, string(nextState), strconv.FormatUint(nextRevision, 10), progress, errorJSON, resultJSON, FormatPersistedTime(now), jobID, strconv.FormatUint(job.Revision, 10), leaseToken)
	if err != nil {
		return contracts.Job{}, err
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		return contracts.Job{}, ErrJobLeaseLost
	}
	if err := tx.Commit(); err != nil {
		return contracts.Job{}, err
	}
	job.State, job.Revision, job.Progress, job.Error, job.Result = nextState, nextRevision, progress, response.Error, &response
	return job, nil
}

// CompleteActionJobForServer resolves a response by request id and the
// authenticated server target. The lease token remains internal to the hub;
// an authenticated node cannot forge another node's response.
func (s *Store) CompleteActionJobForServer(ctx context.Context, serverID contracts.ServerID, response contracts.ActionResponse, now time.Time) (contracts.Job, error) {
	if !validStoreServerID(serverID) || response.RequestID == "" {
		return contracts.Job{}, errors.New("invalid action response")
	}
	rows, err := s.db.QueryContext(ctx, jobSelect+` WHERE target_server_id=? AND action_json IS NOT NULL AND result_json IS NULL AND state IN (?,?) ORDER BY created_at,id LIMIT 256`, string(serverID), string(contracts.JobRunning), string(contracts.JobCancelling))
	if err != nil {
		return contracts.Job{}, err
	}
	var matching contracts.Job
	for rows.Next() {
		job, _, scanErr := scanJob(rows)
		if scanErr != nil {
			_ = rows.Close()
			return contracts.Job{}, scanErr
		}
		if job.Action != nil && job.Action.RequestID == response.RequestID {
			matching = job
			break
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return contracts.Job{}, err
	}
	_ = rows.Close()
	if matching.ID != "" {
		var token string
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(lease_token,'') FROM jobs WHERE id=?`, matching.ID).Scan(&token); err != nil {
			return contracts.Job{}, err
		}
		if token == "" {
			return contracts.Job{}, ErrJobLeaseLost
		}
		return s.CompleteActionJob(ctx, matching.ID, token, response, now)
	}
	return contracts.Job{}, ErrActionJobNotFound
}

func newLeaseToken() (string, error) {
	var raw [24]byte
	if _, err := cryptorand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// ExpireStaleEnrollmentJobs fails enrollment jobs whose authorization window
// has passed without a node completing it, so they stop showing as pending.
func (s *Store) ExpireStaleEnrollmentJobs(ctx context.Context, now time.Time) (int, error) {
	jobs, err := s.ListActiveJobsByKind(ctx, "enrollment")
	if err != nil {
		return 0, err
	}
	expired := 0
	for _, job := range jobs {
		if (job.State != contracts.JobQueued && job.State != contracts.JobRunning) || job.ExpiresAt.After(now) {
			continue
		}
		if _, err := s.TransitionJob(ctx, job.ID, job.Revision, contracts.JobFailed, 100, &contracts.Error{Code: "expired", Message: "the join command expired before the server connected; create a new one", Retryable: true}, now); err != nil {
			if errors.Is(err, ErrJobRevisionConflict) {
				continue
			}
			return expired, err
		}
		expired++
	}
	return expired, nil
}

// OpenEnrollmentJobs returns jobs that can still be used or are being processed
// by the hub. includeOrphans allows clients to reconcile outstanding jobs.
func (s *Store) OpenEnrollmentJobs(ctx context.Context, now time.Time, includeOrphans bool) ([]contracts.Job, error) {
	query := jobSelect + ` WHERE kind='enrollment' AND state IN ('queued','running') AND expires_at>?`
	if !includeOrphans {
		query += ` AND EXISTS (SELECT 1 FROM servers WHERE id=jobs.target_server_id)`
	}
	return s.queryJobs(ctx, query+` ORDER BY expires_at,id LIMIT ?`, FormatPersistedTime(now), MaxDurableJobs)
}

const cancelEnrollmentJobsSQL = `UPDATE jobs SET state='cancelled',cancel_requested=1,progress=100,
	revision=CAST(CAST(revision AS INTEGER)+1 AS TEXT),updated_at=?
	WHERE kind='enrollment' AND state IN ('queued','running','cancelling')`

func cancelDeletedServerEnrollments(ctx context.Context, tx *sql.Tx, id contracts.ServerID, identity []byte) error {
	if _, err := tx.ExecContext(ctx, cancelEnrollmentJobsSQL+` AND target_server_id=?`, FormatPersistedTime(time.Now()), id); err != nil {
		return err
	}
	if identity != nil {
		return saveIdentityState(ctx, tx, identity)
	}
	return nil
}

// CancelOrphanedEnrollmentJobs closes jobs left by older deletion paths.
func (s *Store) CancelOrphanedEnrollmentJobs(ctx context.Context, now time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, cancelEnrollmentJobsSQL+` AND NOT EXISTS (SELECT 1 FROM servers WHERE id=jobs.target_server_id)`, FormatPersistedTime(now))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
