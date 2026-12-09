package modules

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
)

type RemoteDispatcher interface {
	DispatchModule(context.Context, contracts.Server, string, contracts.ModuleLifecycleActionArgs, []byte) (contracts.ActionResponse, error)
}

func (s *Service) runRemoteAction(ctx context.Context, serverID contracts.ServerID, moduleID, operation string, request lifecycleRequest) (contracts.ModuleInstallation, error) {
	var zero contracts.ModuleInstallation
	server, found, err := s.Store.GetServer(ctx, serverID)
	if err != nil {
		return zero, err
	}
	if !found {
		return zero, errors.New("modules: server not found")
	}
	if s.Manager.Remote == nil || server.Role != "node" || server.ConnectionState != "connected" || !slices.Contains(server.Capabilities, contracts.NodeModulesCapability) {
		return zero, ErrModuleExecutorUnavailable
	}
	if _, known := Lookup(moduleID); !known {
		return zero, errors.New("modules: unknown module")
	}
	current, err := s.Store.GetModuleInstallation(ctx, serverID, moduleID)
	if err != nil {
		return zero, err
	}
	if current.Revision != request.ExpectedRevision {
		return zero, monitoring.ErrModuleRevisionConflict
	}

	args := contracts.ModuleLifecycleActionArgs{Operation: operation, Key: request.IdempotencyKey, RequestHash: hashLifecycleRequest(operation, request), Revision: request.ExpectedRevision}
	var archive []byte
	if operation == "install" || operation == "update" {
		if request.Source != nil {
			if request.Manifest != nil || request.ArchiveBase64 != "" || request.ManifestSignatureB64 != "" {
				return zero, errors.New("choose a package source or inline package data")
			}
			manifest, signature, data, err := s.loadPackage(ctx, *request.Source, server, moduleID)
			if err != nil {
				return zero, err
			}
			args.Manifest, args.Signature, archive = &manifest, signature, data
		} else {
			args.Manifest, args.Signature = request.Manifest, request.ManifestSignatureB64
			archive, err = base64.StdEncoding.DecodeString(request.ArchiveBase64)
			if err != nil {
				return zero, errors.New("archive_base64 is not valid base64")
			}
			if request.Manifest != nil {
				if err := s.checkCore(ctx, *request.Manifest, server, PackageSource{}); err != nil {
					return zero, err
				}
			}
		}
		if err := s.Manager.validateRemotePackage(server, moduleID, args, archive); err != nil {
			return zero, err
		}
	}

	response, err := s.Manager.Remote.DispatchModule(ctx, server, moduleID, args, archive)
	if err != nil {
		return zero, err
	}
	if response.Accepted && response.Module != nil {
		return *response.Module, nil
	}
	if response.Error != nil {
		if response.Error.Code == "module_revision_conflict" {
			return zero, monitoring.ErrModuleRevisionConflict
		}
		if response.Error.Code == CodeCoreTooOld || response.Error.Code == CodeCoreTooNew {
			return zero, CoreCompatibilityFromFields(response.Error.Code, response.Error.Fields)
		}
		return zero, errors.New(response.Error.Message)
	}
	return zero, ErrModuleExecutorUnavailable
}

func (m *Manager) validateRemotePackage(server contracts.Server, moduleID string, args contracts.ModuleLifecycleActionArgs, archive []byte) error {
	entry, known := Lookup(moduleID)
	if !known || args.Manifest == nil || args.Manifest.ModuleID != moduleID {
		return errors.New("manifest must match the requested module")
	}
	if err := args.Manifest.Validate(); err != nil {
		return err
	}
	if eligibility := CheckEligibility(server, entry, *args.Manifest); !eligibility.Eligible {
		return fmt.Errorf("modules: server is not eligible: %s", eligibility.Reason)
	}
	if err := validateManifestPolicy(*args.Manifest, entry, server, m.now()); err != nil {
		return err
	}
	if err := m.verifyManifest(InstallRequest{Manifest: *args.Manifest, ManifestSignatureB64: args.Signature}); err != nil {
		return err
	}
	digest := sha256.Sum256(archive)
	if len(archive) > contracts.MaxModuleArchiveBytes || uint64(len(archive)) != args.Manifest.CompressedBytes || args.Manifest.UnpackedBytes > 256<<20 || hex.EncodeToString(digest[:]) != args.Manifest.SHA256 {
		return errors.New("module archive does not match the manifest or exceeds size limits")
	}
	return nil
}

// ExecuteNodeAction runs an authenticated helper request with the node's
// local manager and persists its result for duplicate delivery.
func (m *Manager) ExecuteNodeAction(ctx context.Context, request contracts.ActionRequest, args contracts.ModuleLifecycleActionArgs, archive []byte) contracts.ActionResponse {
	response := contracts.ActionResponse{RequestID: request.RequestID}
	fail := func(code string, err error) contracts.ActionResponse {
		response.Error = &contracts.Error{Code: code, Message: err.Error()}
		return response
	}
	serverID, moduleID := request.TargetServerID, request.Target
	if serverID != m.LocalServerID || !moduleActions[args.Operation] {
		return fail("invalid_module_action", errors.New("module action target or operation is invalid"))
	}
	digest := sha256.Sum256(request.Arguments)
	hash := hex.EncodeToString(digest[:])
	record, found, err := m.Store.GetModuleLifecycleRequest(ctx, serverID, moduleID, args.Key)
	if err != nil {
		return fail("module_lifecycle_failed", err)
	}
	if found {
		if record.RequestHash != hash {
			return fail("idempotency_conflict", errors.New("idempotency key already used for a different module request"))
		}
		if err := json.Unmarshal([]byte(record.ResultJSON), &response); err != nil {
			return fail("module_lifecycle_failed", err)
		}
		response.RequestID = request.RequestID
		return response
	}

	var result contracts.ModuleInstallation
	switch args.Operation {
	case "install", "update":
		server, found, lookupErr := m.Store.GetServer(ctx, serverID)
		if lookupErr != nil {
			return fail("module_lifecycle_failed", lookupErr)
		}
		if !found {
			return fail("invalid_module_action", errors.New("node server record is missing"))
		}
		if m.CoreVersion != "" {
			server.Version = m.CoreVersion
		}
		if err := m.validateRemotePackage(server, moduleID, args, archive); err != nil {
			var incompatible *CoreCompatibilityError
			if errors.As(err, &incompatible) {
				response = fail(incompatible.Code, err)
				response.Error.Fields = incompatible.Fields()
				return response
			}
			return fail("invalid_module_package", err)
		}
		result, err = m.Install(ctx, InstallRequest{ServerID: serverID, ModuleID: moduleID, Manifest: *args.Manifest, ManifestSignatureB64: args.Signature, Archive: archive, ExpectedRevision: args.Revision})
	case "enable":
		result, err = m.Enable(ctx, serverID, moduleID, args.Revision)
	case "disable":
		result, err = m.Disable(ctx, serverID, moduleID, args.Revision)
	case "remove":
		result, err = m.Remove(ctx, serverID, moduleID, args.Revision)
	}
	if err != nil {
		code := "module_lifecycle_failed"
		if errors.Is(err, monitoring.ErrModuleRevisionConflict) {
			code = "module_revision_conflict"
		}
		response = fail(code, err)
		if state, stateErr := m.Store.GetModuleInstallation(ctx, serverID, moduleID); stateErr == nil && state.Revision > args.Revision {
			response.Module = &state
		}
	} else {
		response.Accepted, response.Module = true, &result
	}
	if response.Module != nil && response.Error == nil {
		encoded, err := json.Marshal(response)
		if err == nil {
			err = m.Store.SaveModuleLifecycleRequest(ctx, serverID, moduleID, args.Key, hash, encoded)
		}
		if err != nil {
			response.Accepted = false
			return fail("module_lifecycle_failed", err)
		}
	}
	return response
}
