package monitoring

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

type retentionJob struct {
	id, kind   string
	state      contracts.JobState
	age        time.Duration // since the last update
	expiresIn  time.Duration
	parent, of string // rollout parent, or the target a node action belongs to
}

func insertRetentionJob(t *testing.T, store *Store, now time.Time, job retentionJob) {
	t.Helper()
	var action any
	if job.parent != "" || job.of != "" {
		body, err := json.Marshal(map[string]any{"arguments": map[string]string{"parent_job_id": job.parent, "job_id": job.of}})
		if err != nil {
			t.Fatal(err)
		}
		action = string(body)
	}
	stamp := FormatPersistedTime(now.Add(-job.age))
	if _, err := store.db.ExecContext(t.Context(), `INSERT INTO jobs(id,kind,state,revision,idempotency_key,request_hash,target_server_id,expires_at,action_json,created_at,updated_at) VALUES(?,?,?,'1',?,'hash','server-gone-0123456789',?,?,?,?)`,
		job.id, job.kind, string(job.state), job.id, FormatPersistedTime(now.Add(job.expiresIn)), action, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestPruneRemovesOnlyFinishedJobHistory(t *testing.T) {
	store, err := OpenStore(t.Context(), ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	const old, recent, past, future = 72 * time.Hour, time.Hour, -60 * time.Hour, time.Hour
	ok, failed, running := contracts.JobSucceeded, contracts.JobFailed, contracts.JobRunning
	tests := []struct {
		job  retentionJob
		keep bool
	}{
		{retentionJob{id: "enroll-old", kind: "enrollment", state: ok, age: old, expiresIn: past}, false},
		{retentionJob{id: "enroll-cancelled", kind: "enrollment", state: contracts.JobCancelled, age: old, expiresIn: past}, false},
		{retentionJob{id: "install-old", kind: "ssh-install", state: failed, age: old, expiresIn: past}, false},
		{retentionJob{id: "enroll-recent", kind: "enrollment", state: ok, age: recent, expiresIn: past}, true},
		{retentionJob{id: "enroll-command-valid", kind: "enrollment", state: ok, age: old, expiresIn: future}, true},
		{retentionJob{id: "enroll-queued", kind: "enrollment", state: contracts.JobQueued, age: old, expiresIn: future}, true},
		{retentionJob{id: "install-recovery", kind: "ssh-install", state: contracts.JobRecoveryRequired, age: old, expiresIn: past}, true},
		{retentionJob{id: "action-old", kind: "action", state: ok, age: old, expiresIn: past}, false},
		{retentionJob{id: "action-undelivered", kind: "action", state: contracts.JobQueued, age: old, expiresIn: past}, false},
		// A finished rollout goes away as a whole.
		{retentionJob{id: "update-done", kind: "update", state: ok, age: old, expiresIn: past}, false},
		{retentionJob{id: "node-done", kind: "update-node", state: ok, age: old, expiresIn: past, parent: "update-done"}, false},
		{retentionJob{id: "core-done", kind: "core-update-action", state: ok, age: old, expiresIn: past, of: "node-done"}, false},
		// An unfinished rollout keeps its finished targets and their actions.
		{retentionJob{id: "update-paused", kind: "update", state: contracts.JobPaused, age: old, expiresIn: future}, true},
		{retentionJob{id: "node-paused", kind: "update-node", state: ok, age: old, expiresIn: past, parent: "update-paused"}, true},
		{retentionJob{id: "core-paused", kind: "core-update-action", state: ok, age: old, expiresIn: past, of: "node-paused"}, true},
		// One unfinished target keeps its whole rollout.
		{retentionJob{id: "update-partial", kind: "update", state: failed, age: old, expiresIn: past}, true},
		{retentionJob{id: "node-partial-1", kind: "update-node", state: ok, age: old, expiresIn: past, parent: "update-partial"}, true},
		{retentionJob{id: "node-partial-2", kind: "update-node", state: running, age: old, expiresIn: past, parent: "update-partial"}, true},
	}
	want := int64(0)
	for _, tt := range tests {
		insertRetentionJob(t, store, now, tt.job)
		if !tt.keep {
			want++
		}
	}
	stats, err := store.Prune(t.Context(), now, DefaultRetentionPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if stats.FinishedJobs != want {
		t.Errorf("removed %d jobs, want %d", stats.FinishedJobs, want)
	}
	for _, tt := range tests {
		var found bool
		if err := store.db.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM jobs WHERE id=?)`, tt.job.id).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found != tt.keep {
			t.Errorf("%s: kept=%v, want %v", tt.job.id, found, tt.keep)
		}
	}
}

func TestJobLimitCountsOnlyUnfinishedJobs(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, ":memory:", StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	server := testServer()
	if err := store.EnsureServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	stamp := FormatPersistedTime(now.Add(-time.Hour))
	if _, err := store.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO jobs(id,kind,state,revision,idempotency_key,request_hash,target_server_id,expires_at,created_at,updated_at)
		SELECT 'full-'||i,'enrollment','succeeded','1','full-'||i,'hash','server-gone-0123456789',?,?,? FROM n`,
		MaxDurableJobs, FormatPersistedTime(now.Add(time.Hour)), stamp, stamp); err != nil {
		t.Fatal(err)
	}
	create := func(n int) error {
		id := fmt.Sprintf("enroll-new-%d", n)
		_, _, err := store.CreateJob(ctx, contracts.Job{ID: id, Kind: "enrollment", State: contracts.JobQueued, IdempotencyKey: id, TargetServerID: server.ID, ExpiresAt: now.Add(time.Hour)}, "hash", now)
		return err
	}
	if err := create(1); err != nil {
		t.Fatalf("finished history blocked a new job: %v", err)
	}
	// The newest job must stay visible to workers behind a full history.
	active, err := store.ListActiveJobsByKind(ctx, "enrollment")
	if err != nil || len(active) != 1 || active[0].ID != "enroll-new-1" {
		t.Fatalf("active jobs = %+v, %v", active, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE jobs SET state='queued' WHERE id LIKE 'full-%'`); err != nil {
		t.Fatal(err)
	}
	if err := create(2); !errors.Is(err, ErrJobLimit) || errors.Is(err, ErrStoragePressure) {
		t.Fatalf("limit error = %v, want ErrJobLimit", err)
	}
}
