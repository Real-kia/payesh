package transport

import (
	"context"
	"errors"
	"time"

	"github.com/Real-kia/payesh/internal/contracts"
)

func (a *AgentClient) receiveModuleArchive(envelope contracts.Envelope) error {
	var chunk contracts.ModuleArchiveChunk
	if a.ModuleActionHandler == nil || envelope.Request == "" || DecodeBody(envelope.Body, &chunk) != nil || len(chunk.Data) == 0 || len(chunk.Data) > contracts.ModuleArchiveChunkBytes {
		return errors.New("invalid module archive chunk")
	}
	if chunk.Offset == 0 {
		a.moduleArchiveID, a.moduleArchive = envelope.Request, nil
	}
	if a.moduleArchiveID != envelope.Request || chunk.Offset != len(a.moduleArchive) || len(a.moduleArchive)+len(chunk.Data) > contracts.MaxModuleArchiveBytes {
		return errors.New("invalid module archive offset or size")
	}
	a.moduleArchive = append(a.moduleArchive, chunk.Data...)
	return nil
}

func (a *AgentClient) runModuleAction(ctx context.Context, ws *WebSocket, request contracts.ActionRequest) error {
	send := func(response contracts.ActionResponse) error {
		response.RequestID = request.RequestID
		return ws.WriteEnvelope(contracts.Envelope{Protocol: contracts.NodeProtocol, Message: "action_response", Request: request.RequestID, SentAt: time.Now().UTC(), Body: MustJSON(response)})
	}
	var archive []byte
	if a.moduleArchiveID == request.RequestID {
		archive = a.moduleArchive
	}
	a.moduleArchiveID, a.moduleArchive = "", nil
	if a.ModuleActionHandler == nil || request.Validate(time.Now().UTC()) != nil || request.TargetServerID != a.Identity.ServerID {
		return send(contracts.ActionResponse{Error: &contracts.Error{Code: "invalid_module_action", Message: "module action unavailable or invalid"}})
	}
	a.actionMu.Lock()
	if a.moduleRunning {
		a.actionMu.Unlock()
		return send(contracts.ActionResponse{Error: &contracts.Error{Code: "module_busy", Message: "another module lifecycle action is in progress", Retryable: true}})
	}
	a.moduleRunning = true
	a.actionMu.Unlock()
	go func() {
		defer func() { a.actionMu.Lock(); a.moduleRunning = false; a.actionMu.Unlock() }()
		actionCtx, cancel := context.WithDeadline(ctx, request.Deadline)
		defer cancel()
		response := a.ModuleActionHandler(actionCtx, request, archive)
		if ctx.Err() == nil {
			_ = send(response)
		}
	}()
	return nil
}
