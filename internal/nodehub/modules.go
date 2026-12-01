package nodehub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
	"github.com/Real-kia/payesh/internal/transport"
)

func (h *Hub) DispatchModule(ctx context.Context, server contracts.Server, moduleID string, args contracts.ModuleLifecycleActionArgs, archive []byte) (contracts.ActionResponse, error) {
	var zero contracts.ActionResponse
	h.mu.Lock()
	conn := h.connections[server.ID]
	h.mu.Unlock()
	if conn == nil || !conn.supports(contracts.NodeModulesCapability) {
		return zero, errors.New("node must be connected and support module lifecycle")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return zero, err
	}
	id := "module-" + hex.EncodeToString(nonce[:])
	now := time.Now().UTC()
	request := contracts.ActionRequest{
		Protocol: contracts.HelperProtocol, RequestID: id, IdempotencyKey: id,
		Action: contracts.ModuleLifecycleAction, Target: moduleID, TargetServerID: server.ID,
		ExpectedRevision: server.ConfigurationRevision, Deadline: now.Add(75 * time.Second),
		Arguments: transport.MustJSON(args),
	}
	if len(archive) != 0 {
		h.moduleArchives.Store(id, archive)
		defer h.moduleArchives.Delete(id)
	}
	job := contracts.Job{ID: id, Kind: "module-action", State: contracts.JobQueued, IdempotencyKey: id, TargetServerID: server.ID, ExpiresAt: request.Deadline}
	if _, _, err := h.CreateActionJob(ctx, job, request, id, now); err != nil {
		return zero, err
	}

	ctx, cancel := context.WithDeadline(ctx, request.Deadline)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-ticker.C:
			job, found, err := h.Store.GetJob(ctx, id)
			if err != nil {
				return zero, err
			}
			if !found {
				return zero, errors.New("module action job no longer exists")
			}
			if job.Result != nil {
				return *job.Result, nil
			}
			if job.Error != nil {
				return zero, errors.New(job.Error.Message)
			}
			if job.State == contracts.JobCancelled {
				return zero, errors.New("module action was cancelled")
			}
		}
	}
}

// sendModuleArchive sends bounded chunks before the action that consumes them.
func (h *Hub) sendModuleArchive(ws *transport.WebSocket, action contracts.ActionRequest) error {
	value, ok := h.moduleArchives.Load(action.RequestID)
	if !ok {
		return nil
	}
	archive := value.([]byte)
	for offset := 0; offset < len(archive); offset += contracts.ModuleArchiveChunkBytes {
		end := min(len(archive), offset+contracts.ModuleArchiveChunkBytes)
		chunk := contracts.ModuleArchiveChunk{Offset: offset, Data: archive[offset:end]}
		if err := ws.WriteEnvelope(contracts.Envelope{Protocol: contracts.NodeProtocol, Message: "module_archive", Request: action.RequestID, SentAt: time.Now().UTC(), Body: transport.MustJSON(chunk)}); err != nil {
			return err
		}
	}
	return nil
}
