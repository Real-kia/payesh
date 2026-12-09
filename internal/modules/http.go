package modules

// The modules HTTP adapter exposes the curated catalog and the per-server
// install/enable/disable/remove lifecycle. Package bytes from every source
// are verified
// against the pinned trust registry before anything is written to disk.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/monitoring"
)

const maxRequestBytes = 4 << 20 // module archives are small but real; bound well above manifest-only requests

var moduleServerIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
var moduleIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

type Service struct {
	Store   *monitoring.Store
	Manager *Manager
	Sources SourceLoader
	Catalog *GitHubCatalog
	// Resolver picks the newest module release a server's core can run. It
	// is created on first use when not set.
	Resolver *ReleaseResolver
	// CoreUpdater and AuthorizeCoreUpdate enable upgrade_core_if_needed.
	CoreUpdater         CoreUpdater
	AuthorizeCoreUpdate func(*http.Request) bool
	resolverOnce        sync.Once
}

func (s *Service) resolver() *ReleaseResolver {
	s.resolverOnce.Do(func() {
		if s.Resolver == nil {
			s.Resolver = &ReleaseResolver{Sources: s.Sources}
		}
	})
	return s.Resolver
}

// coreVersion is the core version module compatibility is checked against:
// the running binary for the local server, the reported version for a node.
func (s *Service) coreVersion(server contracts.Server) string {
	if server.ID == s.Manager.LocalServerID && s.Manager.CoreVersion != "" {
		return s.Manager.CoreVersion
	}
	return server.Version
}

// loadPackage loads a module package for server. An unpinned GitHub source
// ("latest" or no version) resolves to the newest release whose min_core and
// max_core admit the server's core, instead of the newest release overall.
func (s *Service) loadPackage(ctx context.Context, source PackageSource, server contracts.Server, moduleID string) (contracts.ModuleManifest, string, []byte, error) {
	core := s.coreVersion(server)
	if source.Kind == "github" && (source.Version == "" || source.Version == "latest") {
		entry, known := Lookup(moduleID)
		if !known {
			return contracts.ModuleManifest{}, "", nil, errors.New("modules: unknown module")
		}
		subject := server
		subject.Version = core
		resolved, _, err := s.resolver().Resolve(ctx, source.Location, moduleID, server.Architecture, func(manifest contracts.ModuleManifest) error {
			return validateManifestPolicy(manifest, entry, subject, s.Manager.now())
		})
		if err != nil {
			return contracts.ModuleManifest{}, "", nil, err
		}
		source = resolved
	}
	manifest, signature, archive, err := s.Sources.Load(ctx, source, moduleID, server.Architecture)
	if err != nil {
		return manifest, signature, archive, err
	}
	if err := s.checkCore(ctx, manifest, server, source); err != nil {
		return manifest, signature, archive, err
	}
	return manifest, signature, archive, nil
}

// checkCore rejects a package the server's core cannot run before anything
// is dispatched or recorded, naming the newest compatible GitHub release when
// one can be found.
func (s *Service) checkCore(ctx context.Context, manifest contracts.ModuleManifest, server contracts.Server, source PackageSource) error {
	core := s.coreVersion(server)
	err := CheckCoreRange(manifest, core)
	var incompatible *CoreCompatibilityError
	if !errors.As(err, &incompatible) {
		return err
	}
	if source.Kind == "github" {
		incompatible.ModuleRelease = source.Version
		if entry, known := Lookup(manifest.ModuleID); known {
			subject := server
			subject.Version = core
			if _, candidate, resolveErr := s.resolver().Resolve(ctx, source.Location, manifest.ModuleID, server.Architecture, func(candidate contracts.ModuleManifest) error {
				return validateManifestPolicy(candidate, entry, subject, s.Manager.now())
			}); resolveErr == nil {
				incompatible.LatestCompatibleModule, incompatible.LatestCompatibleRelease = candidate.Manifest.ModuleVersion, candidate.Release
			}
		}
	}
	return incompatible
}

func NewService(manager *Manager) *Service {
	return &Service{Store: manager.Store, Manager: manager}
}

func (s *Service) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/modules" {
		if r.Method != http.MethodGet {
			writeModulesError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method is not supported for the module catalog", false)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if s.Catalog != nil {
			result := s.Catalog.Fetch(r.Context(), r.URL.Query().Get("refresh") == "true")
			if !result.Stale {
				// A stale catalog means GitHub is unreachable; do not wait on
				// the release index too.
				s.annotateCompatibility(r, result.Items)
			}
			writeModulesJSON(w, http.StatusOK, result)
		} else {
			writeModulesJSON(w, http.StatusOK, CatalogResult{Items: Catalog, Source: "bundled"})
		}
		return
	}
	const prefix = "/api/v1/servers/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		writeModulesError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, prefix), "/"), "/")
	if len(parts) < 2 || parts[1] != "modules" || !moduleServerIDPattern.MatchString(parts[0]) {
		writeModulesError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	serverID := contracts.ServerID(parts[0])
	switch len(parts) {
	case 2:
		if r.Method != http.MethodGet {
			writeModulesError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method is not supported for module status", false)
			return
		}
		s.status(w, r, serverID)
	case 4:
		if !moduleIDPattern.MatchString(parts[2]) || r.Method != http.MethodPost {
			writeModulesError(w, http.StatusNotFound, "not_found", "resource not found", false)
			return
		}
		s.lifecycle(w, r, serverID, parts[2], parts[3])
	default:
		writeModulesError(w, http.StatusNotFound, "not_found", "resource not found", false)
	}
}

func (s *Service) status(w http.ResponseWriter, r *http.Request, serverID contracts.ServerID) {
	installations, err := s.Store.ListModuleInstallations(r.Context(), serverID)
	if err != nil {
		writeModulesError(w, http.StatusInternalServerError, "storage_error", "could not read module installations", true)
		return
	}
	writeModulesJSON(w, http.StatusOK, struct {
		Items []contracts.ModuleInstallation `json:"items"`
	}{installations})
}

type lifecycleRequest struct {
	IdempotencyKey       string                    `json:"idempotency_key"`
	ExpectedRevision     uint64                    `json:"expected_revision,string"`
	Manifest             *contracts.ModuleManifest `json:"manifest,omitempty"`
	ManifestSignatureB64 string                    `json:"manifest_signature_b64,omitempty"`
	ArchiveBase64        string                    `json:"archive_base64,omitempty"`
	Source               *PackageSource            `json:"source,omitempty"`
	// UpgradeCoreIfNeeded runs the signed core update on the server first
	// when the chosen module release needs a newer core. omitempty keeps the
	// request hash of every request without it unchanged.
	UpgradeCoreIfNeeded bool `json:"upgrade_core_if_needed,omitempty"`
}

var moduleActions = map[string]bool{"install": true, "update": true, "enable": true, "disable": true, "remove": true}

func (s *Service) lifecycle(w http.ResponseWriter, r *http.Request, serverID contracts.ServerID, moduleID, action string) {
	if !moduleActions[action] {
		writeModulesError(w, http.StatusNotFound, "not_found", "resource not found", false)
		return
	}
	var request lifecycleRequest
	if !decodeModulesRequest(w, r, &request) {
		return
	}
	if request.IdempotencyKey == "" || len(request.IdempotencyKey) > 128 {
		writeModulesError(w, http.StatusBadRequest, "invalid_idempotency_key", "idempotency_key must be 1..128 characters", false)
		return
	}
	hash := hashLifecycleRequest(action, request)
	if record, found, err := s.Store.GetModuleLifecycleRequest(r.Context(), serverID, moduleID, request.IdempotencyKey); err != nil {
		writeModulesError(w, http.StatusInternalServerError, "storage_error", "could not read module request history", true)
		return
	} else if found {
		if record.RequestHash != hash {
			writeModulesError(w, http.StatusConflict, "idempotency_conflict", "idempotency_key was already used for a different module request", false)
			return
		}
		var installation contracts.ModuleInstallation
		if err := json.Unmarshal([]byte(record.ResultJSON), &installation); err != nil {
			writeModulesError(w, http.StatusInternalServerError, "storage_error", "stored module result is invalid", true)
			return
		}
		writeModulesJSON(w, http.StatusOK, installation)
		return
	}

	if request.UpgradeCoreIfNeeded && s.startCoreFirst(w, r, serverID, moduleID, action, request) {
		return
	}
	installation, err := s.runAction(r, serverID, moduleID, action, request)
	if err != nil {
		var incompatible *CoreCompatibilityError
		switch {
		case errors.As(err, &incompatible):
			writeModulesJSON(w, http.StatusConflict, contracts.Error{Code: incompatible.Code, Message: incompatible.Error(), Fields: incompatible.Fields()})
		case errors.Is(err, monitoring.ErrModuleRevisionConflict):
			writeModulesError(w, http.StatusConflict, "module_revision_conflict", "module state changed; reload before retrying", false)
		case errors.Is(err, ErrModuleExecutorUnavailable):
			writeModulesError(w, http.StatusServiceUnavailable, "module_executor_unavailable", "authenticated module execution is not configured", false)
		default:
			writeModulesError(w, http.StatusBadRequest, "module_lifecycle_failed", err.Error(), false)
		}
		return
	}
	if serverID != s.Manager.LocalServerID {
		// The hub commits remote results and their replay records together
		// before reporting the job complete.
		writeModulesJSON(w, http.StatusOK, installation)
		return
	}
	encoded, err := json.Marshal(installation)
	if err != nil {
		writeModulesError(w, http.StatusInternalServerError, "storage_error", "could not encode module result", true)
		return
	}
	if err := s.Store.SaveModuleLifecycleRequest(r.Context(), serverID, moduleID, request.IdempotencyKey, hash, encoded); err != nil {
		writeModulesError(w, http.StatusInternalServerError, "storage_error", "could not persist module request result", true)
		return
	}
	writeModulesJSON(w, http.StatusOK, installation)
}

func (s *Service) runAction(r *http.Request, serverID contracts.ServerID, moduleID, action string, request lifecycleRequest) (contracts.ModuleInstallation, error) {
	if serverID != s.Manager.LocalServerID {
		return s.runRemoteAction(r.Context(), serverID, moduleID, action, request)
	}
	switch action {
	case "install", "update":
		if request.Source != nil {
			if request.Manifest != nil || request.ArchiveBase64 != "" || request.ManifestSignatureB64 != "" {
				return contracts.ModuleInstallation{}, errors.New("choose a package source or inline package data")
			}
			server, found, err := s.Store.GetServer(r.Context(), serverID)
			if err != nil {
				return contracts.ModuleInstallation{}, err
			}
			if !found {
				return contracts.ModuleInstallation{}, errors.New("server not found")
			}
			manifest, signature, archive, err := s.loadPackage(r.Context(), *request.Source, server, moduleID)
			if err != nil {
				return contracts.ModuleInstallation{}, err
			}
			return s.Manager.Install(r.Context(), InstallRequest{ServerID: serverID, ModuleID: moduleID, Manifest: manifest, ManifestSignatureB64: signature, Archive: archive, ExpectedRevision: request.ExpectedRevision})
		}
		if request.Manifest == nil {
			return contracts.ModuleInstallation{}, errors.New("manifest is required to install a module")
		}
		archive, err := base64.StdEncoding.DecodeString(request.ArchiveBase64)
		if err != nil {
			return contracts.ModuleInstallation{}, errors.New("archive_base64 is not valid base64")
		}
		if server, found, err := s.Store.GetServer(r.Context(), serverID); err == nil && found {
			if err := s.checkCore(r.Context(), *request.Manifest, server, PackageSource{}); err != nil {
				return contracts.ModuleInstallation{}, err
			}
		}
		return s.Manager.Install(r.Context(), InstallRequest{
			ServerID: serverID, ModuleID: moduleID, Manifest: *request.Manifest,
			ManifestSignatureB64: request.ManifestSignatureB64, Archive: archive,
			ExpectedRevision: request.ExpectedRevision,
		})
	case "enable":
		return s.Manager.Enable(r.Context(), serverID, moduleID, request.ExpectedRevision)
	case "disable":
		return s.Manager.Disable(r.Context(), serverID, moduleID, request.ExpectedRevision)
	case "remove":
		return s.Manager.Remove(r.Context(), serverID, moduleID, request.ExpectedRevision)
	default:
		return contracts.ModuleInstallation{}, errors.New("unsupported module action")
	}
}

func hashLifecycleRequest(action string, request lifecycleRequest) string {
	encoded, _ := json.Marshal(struct {
		Action string `json:"action"`
		lifecycleRequest
	}{action, request})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func decodeModulesRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeModulesError(w, http.StatusBadRequest, "invalid_request", "request body is invalid", false)
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeModulesError(w, http.StatusBadRequest, "invalid_request", "request body must contain one JSON value", false)
		return false
	}
	return true
}

func writeModulesError(w http.ResponseWriter, status int, code, message string, retryable bool) {
	writeModulesJSON(w, status, contracts.Error{Code: code, Message: message, Retryable: retryable})
}

func writeModulesJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil || len(data)+1 > contracts.MaxEnvelopeBytes {
		data = []byte(`{"code":"response_too_large","message":"response exceeds the size limit","retryable":false}`)
		status = http.StatusRequestEntityTooLarge
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}
