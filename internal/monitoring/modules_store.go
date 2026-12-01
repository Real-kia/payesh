package monitoring

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

// ErrModuleRevisionConflict is returned when a lifecycle transition's
// expected revision no longer matches the durable row, mirroring the traffic
// allowance CAS convention so a stale browser tab cannot silently overwrite a
// concurrent install/enable/disable/remove action.
var ErrModuleRevisionConflict = errors.New("module_revision_conflict")

// GetModuleInstallation returns the durable per-server module lifecycle
// state. A server that has never touched this module has no row; that is
// reported as the synthetic "unavailable" state at revision 0 rather than an
// error, so callers can always CAS from a known starting point.
func (s *Store) GetModuleInstallation(ctx context.Context, serverID contracts.ServerID, moduleID string) (contracts.ModuleInstallation, error) {
	if !validStoreServerID(serverID) {
		return contracts.ModuleInstallation{}, errors.New("server_id must be a bounded URL-safe identifier")
	}
	if !isSafeMetricName(moduleID) {
		return contracts.ModuleInstallation{}, errors.New("module_id is invalid")
	}
	row := s.db.QueryRowContext(ctx, `SELECT version,state,revision,updated_at,error_json FROM module_installations WHERE server_id=? AND module_id=?`, string(serverID), moduleID)
	installation, err := scanModuleInstallation(row, serverID, moduleID)
	if errors.Is(err, sql.ErrNoRows) {
		return contracts.ModuleInstallation{ServerID: serverID, ModuleID: moduleID, State: contracts.ModuleUnavailable, Revision: 0, UpdatedAt: time.Now().UTC()}, nil
	}
	return installation, err
}

// ListModuleInstallations returns every module a server has ever touched.
// Modules never staged on this server are not represented; the catalog is
// the source of truth for what is offered.
func (s *Store) ListModuleInstallations(ctx context.Context, serverID contracts.ServerID) ([]contracts.ModuleInstallation, error) {
	if !validStoreServerID(serverID) {
		return nil, errors.New("server_id must be a bounded URL-safe identifier")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT module_id,version,state,revision,updated_at,error_json FROM module_installations WHERE server_id=? ORDER BY module_id ASC`, string(serverID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	installations := make([]contracts.ModuleInstallation, 0, 8)
	for rows.Next() {
		var moduleID, version, state, updatedAt string
		var revision int64
		var errorJSON sql.NullString
		if err := rows.Scan(&moduleID, &version, &state, &revision, &updatedAt, &errorJSON); err != nil {
			return nil, err
		}
		installation, err := buildModuleInstallation(serverID, moduleID, version, state, revision, updatedAt, errorJSON)
		if err != nil {
			return nil, err
		}
		installations = append(installations, installation)
	}
	return installations, rows.Err()
}

func scanModuleInstallation(row *sql.Row, serverID contracts.ServerID, moduleID string) (contracts.ModuleInstallation, error) {
	var version, state, updatedAt string
	var revision int64
	var errorJSON sql.NullString
	if err := row.Scan(&version, &state, &revision, &updatedAt, &errorJSON); err != nil {
		return contracts.ModuleInstallation{}, err
	}
	return buildModuleInstallation(serverID, moduleID, version, state, revision, updatedAt, errorJSON)
}

func buildModuleInstallation(serverID contracts.ServerID, moduleID, version, state string, revision int64, updatedAt string, errorJSON sql.NullString) (contracts.ModuleInstallation, error) {
	parsedUpdatedAt, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return contracts.ModuleInstallation{}, err
	}
	installation := contracts.ModuleInstallation{
		ServerID: serverID, ModuleID: moduleID, Version: version,
		State: contracts.ModuleState(state), Revision: uint64(revision), UpdatedAt: parsedUpdatedAt,
	}
	if errorJSON.Valid && errorJSON.String != "" {
		var moduleError contracts.Error
		if err := json.Unmarshal([]byte(errorJSON.String), &moduleError); err != nil {
			return contracts.ModuleInstallation{}, err
		}
		installation.Error = &moduleError
	}
	return installation, nil
}

// TransitionModuleInstallation atomically compare-and-swaps the durable
// lifecycle row from expectedRevision to next, stamping the new revision and
// timestamp itself. A mismatch (including "no row yet" when expectedRevision
// is nonzero, or "row already exists" when it is zero) fails closed with
// ErrModuleRevisionConflict rather than silently reordering two concurrent
// lifecycle requests for the same module.
func (s *Store) TransitionModuleInstallation(ctx context.Context, serverID contracts.ServerID, moduleID string, expectedRevision uint64, next contracts.ModuleInstallation) (contracts.ModuleInstallation, error) {
	next.Revision = 0
	return s.transitionModuleInstallation(ctx, serverID, moduleID, expectedRevision, next, "", "")
}

// TransitionModuleInstallationAudited performs the module CAS and its
// redacted lifecycle audit insert in one SQLite transaction. A successful
// state transition therefore cannot become durable without its audit record.
func (s *Store) TransitionModuleInstallationAudited(ctx context.Context, serverID contracts.ServerID, moduleID string, expectedRevision uint64, next contracts.ModuleInstallation, action, result string) (contracts.ModuleInstallation, error) {
	if action == "" || result == "" {
		return contracts.ModuleInstallation{}, errors.New("module audit action and result are required")
	}
	next.Revision = 0
	return s.transitionModuleInstallation(ctx, serverID, moduleID, expectedRevision, next, action, result)
}

func (s *Store) transitionModuleInstallation(ctx context.Context, serverID contracts.ServerID, moduleID string, expectedRevision uint64, next contracts.ModuleInstallation, auditAction, auditResult string) (contracts.ModuleInstallation, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return contracts.ModuleInstallation{}, err
	}
	defer tx.Rollback()
	installation, err := transitionModuleInstallationTx(ctx, tx, serverID, moduleID, expectedRevision, next, auditAction, auditResult, time.Now())
	if err != nil {
		return contracts.ModuleInstallation{}, err
	}
	if err := tx.Commit(); err != nil {
		return contracts.ModuleInstallation{}, err
	}
	return installation, nil
}

func transitionModuleInstallationTx(ctx context.Context, tx *sql.Tx, serverID contracts.ServerID, moduleID string, expectedRevision uint64, next contracts.ModuleInstallation, auditAction, auditResult string, now time.Time) (contracts.ModuleInstallation, error) {
	if !validStoreServerID(serverID) {
		return contracts.ModuleInstallation{}, errors.New("server_id must be a bounded URL-safe identifier")
	}
	if !isSafeMetricName(moduleID) {
		return contracts.ModuleInstallation{}, errors.New("module_id is invalid")
	}
	if expectedRevision == ^uint64(0) {
		return contracts.ModuleInstallation{}, errors.New("module revision is exhausted")
	}
	next.ServerID, next.ModuleID = serverID, moduleID
	if next.Revision == 0 {
		next.Revision = expectedRevision + 1
	}
	if next.Revision <= expectedRevision || next.Revision > uint64(^uint64(0)>>1) {
		return contracts.ModuleInstallation{}, ErrModuleRevisionConflict
	}
	next.UpdatedAt = now.UTC()
	if err := next.Validate(); err != nil {
		return contracts.ModuleInstallation{}, err
	}
	var errorJSON any
	if next.Error != nil {
		encoded, err := json.Marshal(next.Error)
		if err != nil {
			return contracts.ModuleInstallation{}, err
		}
		errorJSON = string(encoded)
	}
	if err := requireServerCommandAuthorityTx(ctx, tx, serverID); err != nil {
		return contracts.ModuleInstallation{}, err
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO module_installations(server_id,module_id,version,state,revision,updated_at,error_json) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(server_id,module_id) DO UPDATE SET version=excluded.version,state=excluded.state,revision=excluded.revision,updated_at=excluded.updated_at,error_json=excluded.error_json
WHERE module_installations.revision=?`,
		string(serverID), moduleID, next.Version, string(next.State), int64(next.Revision), FormatPersistedTime(next.UpdatedAt), errorJSON, int64(expectedRevision))
	if err != nil {
		return contracts.ModuleInstallation{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return contracts.ModuleInstallation{}, err
	}
	if changed != 1 {
		return contracts.ModuleInstallation{}, ErrModuleRevisionConflict
	}
	if auditAction != "" {
		auditID := fmt.Sprintf("module:%s:%s:%d", serverID, moduleID, next.Revision)
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events(id,occurred_at,actor_type,action,target_type,target_id,result,revision,redacted) VALUES(?,?,?,?,?,?,?,?,1)`,
			auditID, FormatPersistedTime(next.UpdatedAt), "system", auditAction, "module", fmt.Sprintf("%s/%s", serverID, moduleID), auditResult, int64(next.Revision)); err != nil {
			return contracts.ModuleInstallation{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM audit_events WHERE id IN (SELECT id FROM audit_events ORDER BY occurred_at DESC,id DESC LIMIT -1 OFFSET ?)`, MaxAuditEvents); err != nil {
		return contracts.ModuleInstallation{}, err
	}
	return next, nil
}

// ModuleLifecycleRequestRecord is the stored outcome of one idempotent
// install/enable/disable/remove request, mirroring
// TrafficAllowanceRequestRecord.
type ModuleLifecycleRequestRecord struct {
	RequestHash string
	ResultJSON  string
}

func (s *Store) GetModuleLifecycleRequest(ctx context.Context, serverID contracts.ServerID, moduleID, idempotencyKey string) (ModuleLifecycleRequestRecord, bool, error) {
	if !validStoreServerID(serverID) || !isSafeMetricName(moduleID) || idempotencyKey == "" || len(idempotencyKey) > 128 {
		return ModuleLifecycleRequestRecord{}, false, errors.New("invalid module lifecycle request identity")
	}
	var record ModuleLifecycleRequestRecord
	err := s.db.QueryRowContext(ctx, `SELECT request_hash,result_json FROM module_lifecycle_requests WHERE server_id=? AND module_id=? AND idempotency_key=?`, string(serverID), moduleID, idempotencyKey).Scan(&record.RequestHash, &record.ResultJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return ModuleLifecycleRequestRecord{}, false, nil
	}
	if err != nil {
		return ModuleLifecycleRequestRecord{}, false, err
	}
	return record, true, nil
}

func (s *Store) SaveModuleLifecycleRequest(ctx context.Context, serverID contracts.ServerID, moduleID, idempotencyKey, requestHash string, resultJSON []byte) error {
	if !validStoreServerID(serverID) || !isSafeMetricName(moduleID) || idempotencyKey == "" || len(idempotencyKey) > 128 || requestHash == "" || len(requestHash) > 128 || len(resultJSON) == 0 || len(resultJSON) > contracts.MaxEnvelopeBytes {
		return errors.New("invalid module lifecycle request record")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO module_lifecycle_requests(server_id,module_id,idempotency_key,request_hash,result_json,created_at) VALUES(?,?,?,?,?,?)`,
		string(serverID), moduleID, idempotencyKey, requestHash, string(resultJSON), FormatPersistedTime(time.Now()))
	return err
}

func (s *Store) populateServerModules(ctx context.Context, servers []contracts.Server) error {
	if len(servers) == 0 {
		return nil
	}
	ids := make([]any, 0, len(servers))
	byID := make(map[contracts.ServerID]map[string]contracts.ServerModule, len(servers))
	for i := range servers {
		server := &servers[i]
		server.Modules = make(map[string]contracts.ServerModule)
		ids = append(ids, server.ID)
		byID[server.ID] = server.Modules
	}
	placeholders := strings.Repeat("?,", len(ids)-1) + "?"
	rows, err := s.readDB().QueryContext(ctx, `SELECT server_id,module_id,version,state,revision FROM module_installations WHERE server_id IN (`+placeholders+`) AND state IN ('installed-disabled','enabled','updating','removing')`, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var serverID contracts.ServerID
		var moduleID string
		var module contracts.ServerModule
		if err := rows.Scan(&serverID, &moduleID, &module.Version, &module.State, &module.Revision); err != nil {
			return err
		}
		byID[serverID][moduleID] = module
	}
	return rows.Err()
}

// recordRemoteModuleResultTx commits the node's lifecycle revision and its
// successful API replay record together with the WebSocket job result.
func recordRemoteModuleResultTx(ctx context.Context, tx *sql.Tx, action contracts.ActionRequest, response *contracts.ActionResponse, now time.Time) error {
	if response.Module == nil && !response.Accepted {
		return nil
	}
	var args contracts.ModuleLifecycleActionArgs
	if err := json.Unmarshal(action.Arguments, &args); err != nil {
		return err
	}
	next := response.Module
	if next == nil || next.ServerID != action.TargetServerID || next.ModuleID != action.Target || next.Validate() != nil ||
		next.Revision <= args.Revision || len(args.RequestHash) != 64 || len(args.Key) == 0 || len(args.Key) > 128 {
		return errors.New("invalid remote module result")
	}
	switch args.Operation {
	case "install", "update", "enable", "disable", "remove":
	default:
		return errors.New("invalid remote module operation")
	}

	var recordedHash, recordedJSON string
	err := tx.QueryRowContext(ctx, `SELECT request_hash,result_json FROM module_lifecycle_requests WHERE server_id=? AND module_id=? AND idempotency_key=?`, next.ServerID, next.ModuleID, args.Key).Scan(&recordedHash, &recordedJSON)
	if err == nil {
		if recordedHash != args.RequestHash {
			return errors.New("remote module idempotency conflict")
		}
		// A concurrent retry delivered the same successful operation.
		return json.Unmarshal([]byte(recordedJSON), next)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	outcome := "failure"
	if response.Accepted {
		outcome = "success"
	}
	updated, err := transitionModuleInstallationTx(ctx, tx, next.ServerID, next.ModuleID, args.Revision, *next, "module."+args.Operation, outcome, now)
	if errors.Is(err, ErrModuleRevisionConflict) {
		response.Accepted = false
		response.Module = nil
		response.Error = &contracts.Error{Code: "module_revision_conflict", Message: "module state changed before the node result was committed"}
		return nil
	}
	if err != nil {
		return err
	}
	response.Module = &updated
	if !response.Accepted {
		return nil
	}
	result, err := json.Marshal(updated)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO module_lifecycle_requests(server_id,module_id,idempotency_key,request_hash,result_json,created_at) VALUES(?,?,?,?,?,?)`, updated.ServerID, updated.ModuleID, args.Key, args.RequestHash, string(result), FormatPersistedTime(now))
	return err
}
