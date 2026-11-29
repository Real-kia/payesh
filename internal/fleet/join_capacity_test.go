package fleet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/transport"
)

func TestJoinCommandCapacityTracksJobsAndReleasesOnDelete(t *testing.T) {
	svc, _, target, job := joinFixture(t)
	ctx := t.Context()
	svc.Now = func() time.Time { return job.ExpiresAt.Add(-10 * time.Minute) }
	ca, err := transport.NewPersistentCertificateAuthority(svc.now(), svc.Store)
	if err != nil {
		t.Fatal(err)
	}
	svc.Authority = ca

	issue := func(id contracts.ServerID, job contracts.Job) *httptest.ResponseRecorder {
		t.Helper()
		enrollment, err := ca.IssueEnrollmentWithTTL(id, svc.now(), job.ExpiresAt.Sub(svc.now()))
		if err != nil {
			t.Fatal(err)
		}
		return postJoinCommand(svc, id, job.ID, enrollment.Token)
	}
	settings, _, err := svc.Store.StorageSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.MaxOpenJoinCommands = 1
	if err := svc.Store.SaveStorageSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	first := issue(target, job)
	if first.Code != http.StatusCreated {
		t.Fatalf("first command = %d %s", first.Code, first.Body)
	}
	var token string
	for _, script := range svc.joinScripts {
		token = script.Token
	}
	other := contracts.ServerID("server-capacity-0002")
	if err := svc.Store.EnsureServer(ctx, contracts.Server{ID: other, Name: "Other node", Role: "node", Platform: "linux", Architecture: "amd64", ConnectionState: "never-connected", FreshnessState: "unknown"}); err != nil {
		t.Fatal(err)
	}
	second, _, err := svc.Store.CreateJob(ctx, contracts.Job{
		ID: "enrollment-capacity-2", Kind: "enrollment", State: contracts.JobQueued, TargetServerID: other,
		IdempotencyKey: "test-2", ExpiresAt: job.ExpiresAt.Add(time.Minute),
	}, "hash", svc.now())
	if err != nil {
		t.Fatal(err)
	}
	rejection := issue(other, second)
	assertJoinCapacity(t, rejection, "join_commands_limit", "600")

	settings, _, err = svc.Store.StorageSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.MaxOpenJoinCommands = 2
	if err := svc.Store.SaveStorageSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if result := postJoinCommand(svc, target, job.ID, token); result.Code != http.StatusCreated {
		t.Fatalf("command after raising limit = %d %s", result.Code, result.Body)
	}

	if err := ca.RevokeServerForDeletion(target, func(snapshot []byte) error {
		return svc.Store.DeleteServerWithIdentity(ctx, target, 0, snapshot)
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := transport.NewPersistentCertificateAuthority(svc.now(), svc.Store)
	if err != nil {
		t.Fatal(err)
	}
	if ca.ValidateEnrollmentToken(target, token, svc.now()) == nil || reloaded.ValidateEnrollmentToken(target, token, svc.now()) == nil {
		t.Fatal("deleted server's token is still valid")
	}
	deletedJob, _, err := svc.Store.GetJob(ctx, job.ID)
	if err != nil || deletedJob.State != contracts.JobCancelled {
		t.Fatalf("deleted server's job = %+v, %v", deletedJob, err)
	}
	otherTokenExpiry, _ := ca.EnrollmentExpiresAt(target, token)
	if !otherTokenExpiry.IsZero() {
		t.Fatal("deleted token still has an active expiry")
	}
	thirdID := contracts.ServerID("server-capacity-0003")
	if err := svc.Store.EnsureServer(ctx, contracts.Server{ID: thirdID, Name: "Third node", Role: "node", Platform: "linux", Architecture: "amd64", ConnectionState: "never-connected", FreshnessState: "unknown"}); err != nil {
		t.Fatal(err)
	}
	third, _, err := svc.Store.CreateJob(ctx, contracts.Job{
		ID: "enrollment-capacity-3", Kind: "enrollment", State: contracts.JobQueued, TargetServerID: thirdID,
		IdempotencyKey: "test-3", ExpiresAt: job.ExpiresAt,
	}, "hash", svc.now())
	if err != nil {
		t.Fatal(err)
	}
	if result := issue(thirdID, third); result.Code != http.StatusCreated {
		t.Fatalf("command after deleting server = %d %s", result.Code, result.Body)
	}
}

func TestJoinCommandCapacityReleasesOnTerminalJob(t *testing.T) {
	for _, state := range []contracts.JobState{contracts.JobSucceeded, contracts.JobFailed, contracts.JobCancelled} {
		t.Run(string(state), func(t *testing.T) {
			svc, _, target, job := joinFixture(t)
			ctx := t.Context()
			settings, _, _ := svc.Store.StorageSettings(ctx)
			settings.MaxOpenJoinCommands = 1
			if err := svc.Store.SaveStorageSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			const token = "tok_abcdefghijklmnop"
			if resp := postJoinCommand(svc, target, job.ID, token); resp.Code != http.StatusCreated {
				t.Fatalf("first command = %d %s", resp.Code, resp.Body)
			}
			if _, err := svc.Store.TransitionJob(ctx, job.ID, job.Revision, state, 100, nil, svc.now()); err != nil {
				t.Fatal(err)
			}
			job.ID += "-next"
			job.IdempotencyKey += "-next"
			next, _, err := svc.Store.CreateJob(ctx, job, "hash", svc.now())
			if err != nil {
				t.Fatal(err)
			}
			if resp := postJoinCommand(svc, target, next.ID, token); resp.Code != http.StatusCreated {
				t.Fatalf("new command = %d %s", resp.Code, resp.Body)
			}
		})
	}
}

func TestJoinLinkCapacityTracksRemainingUsesAndRuntimeLimit(t *testing.T) {
	svc, _ := linkFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	svc.Now = func() time.Time { return now }
	ctx := t.Context()
	settings, _, _ := svc.Store.StorageSettings(ctx)
	settings.MaxOpenJoinLinks = 1
	if err := svc.Store.SaveStorageSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	create := func() *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		svc.JoinLinksHandler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "https://dash.example.test/api/v1/join-links", strings.NewReader(`{"max_uses":1}`)))
		return res
	}
	first := create()
	if first.Code != http.StatusCreated {
		t.Fatalf("first link = %d %s", first.Code, first.Body)
	}
	assertJoinCapacity(t, create(), "join_links_limit", "86400")
	var link joinLinkView
	if err := json.Unmarshal(first.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	if status, body := fetchLinkScript(svc, link.Command, "test-node"); status != http.StatusOK {
		t.Fatalf("use link = %d %s", status, body)
	}
	if res := create(); res.Code != http.StatusCreated {
		t.Fatalf("link after exhausting first = %d %s", res.Code, res.Body)
	}

	settings, _, _ = svc.Store.StorageSettings(ctx)
	settings.MaxOpenJoinLinks = 2
	if err := svc.Store.SaveStorageSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if res := create(); res.Code != http.StatusCreated {
		t.Fatalf("link after raising limit = %d %s", res.Code, res.Body)
	}
}

func postJoinCommand(svc *InstallService, target contracts.ServerID, jobID, token string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	body := fmt.Sprintf(`{"job_id":%q,"token":%q}`, jobID, token)
	svc.JoinScriptHandler().ServeHTTP(res, httptest.NewRequest(http.MethodPost, "https://dash.example.test/api/v1/servers/"+string(target)+"/join-script", strings.NewReader(body)))
	return res
}

func assertJoinCapacity(t *testing.T, result *httptest.ResponseRecorder, code, retryAfter string) {
	t.Helper()
	var response contracts.Error
	if result.Code != http.StatusTooManyRequests || result.Header().Get("Retry-After") != retryAfter ||
		json.Unmarshal(result.Body.Bytes(), &response) != nil || response.Code != code ||
		response.Fields["limit"] != "1" || response.Fields["current_count"] != "1" || response.Fields["oldest_expires_at"] == "" {
		t.Fatalf("capacity response = %d, Retry-After %q, %s", result.Code, result.Header().Get("Retry-After"), result.Body)
	}
}
