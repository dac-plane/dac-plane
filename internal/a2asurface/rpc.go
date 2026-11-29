package a2asurface

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

type rpcRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (h *handler) rpc(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	e, _, status := h.activeAgent(r)
	if status != http.StatusOK {
		httpFailure(w, status)
		return
	}

	var call rpcRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || !json.Valid(body) {
		writeRPCError(w, nil, -32700, "Invalid JSON payload")
		return
	}
	if json.Unmarshal(body, &call) != nil || call.Version != "2.0" || call.Method == "" || !validRPCID(call.ID) {
		writeRPCError(w, nil, -32600, "Request payload validation error")
		return
	}
	if call.ID == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !supportsVersion(r) {
		writeRPCError(w, call.ID, -32009, "Version not supported")
		return
	}
	switch call.Method {
	case "GetTask":
		h.getTask(w, r, e, call)
	case "SendMessage", "SendStreamingMessage", "ListTasks", "CancelTask", "SubscribeToTask":
		writeRPCError(w, call.ID, -32004, "Unsupported operation")
	default:
		writeRPCError(w, call.ID, -32601, "Method not found")
	}
}

func supportsVersion(r *http.Request) bool {
	header, query := r.Header.Values("A2A-Version"), r.URL.Query()["A2A-Version"]
	if len(header)+len(query) == 0 || len(header) > 1 || len(query) > 1 {
		return false
	}
	return (len(header) == 0 || header[0] == version) && (len(query) == 0 || query[0] == version)
}

func validRPCID(id json.RawMessage) bool {
	switch {
	case len(id) == 0, bytes.Equal(id, []byte("null")):
		return true
	case id[0] == '"', id[0] == '-', id[0] >= '0' && id[0] <= '9':
		return true
	default:
		return false
	}
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	writeJSON(w, rpcResponse{Version: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}})
}

type taskRecord struct {
	ID        string    `json:"task_id"`
	Tenant    string    `json:"tenant_id"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
	Agent     *struct {
		ID string `json:"agent_id"`
	} `json:"agent"`
}

func (h *handler) getTask(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	var args struct {
		ID            string `json:"id"`
		Tenant        string `json:"tenant"`
		HistoryLength int32  `json:"historyLength"`
	}
	if json.Unmarshal(call.Params, &args) != nil || args.ID == "" || args.Tenant != "" || args.HistoryLength < 0 {
		writeRPCError(w, call.ID, -32602, "Invalid parameters")
		return
	}
	if !validID(args.ID) {
		writeRPCError(w, call.ID, -32001, "Task not found")
		return
	}
	var view struct {
		Task taskRecord `json:"task"`
	}
	status := h.readSurface(r.Context(), e, "/tasks/"+args.ID, &view)
	switch status {
	case http.StatusNotFound, http.StatusForbidden:
		writeRPCError(w, call.ID, -32001, "Task not found")
		return
	case http.StatusUnauthorized:
		httpFailure(w, status)
		return
	case http.StatusOK:
		// The path identifies an agent endpoint. A caller authorized to read
		// several agents' work can still only read this agent's tasks here.
		if view.Task.ID != args.ID || view.Task.Tenant != e.tenant || view.Task.Agent == nil || view.Task.Agent.ID != e.agent {
			writeRPCError(w, call.ID, -32001, "Task not found")
			return
		}
	default:
		writeRPCError(w, call.ID, -32603, "Internal error")
		return
	}
	state := taskState(view.Task.State)
	if state == "" || view.Task.UpdatedAt.IsZero() {
		writeRPCError(w, call.ID, -32603, "Internal error")
		return
	}
	writeJSON(w, rpcResponse{Version: "2.0", ID: call.ID, Result: map[string]any{
		"id": view.Task.ID, "contextId": view.Task.ID,
		"status": map[string]any{"state": state, "timestamp": view.Task.UpdatedAt.UTC()},
	}})
}

func taskState(state string) string {
	switch state {
	case "draft", "queued":
		return "TASK_STATE_SUBMITTED"
	case "running", "verifying", "cancelling":
		return "TASK_STATE_WORKING"
	case "waiting_input", "ready_for_review":
		return "TASK_STATE_INPUT_REQUIRED"
	case "succeeded":
		return "TASK_STATE_COMPLETED"
	case "failed":
		return "TASK_STATE_FAILED"
	case "rejected":
		return "TASK_STATE_REJECTED"
	case "cancelled":
		return "TASK_STATE_CANCELED"
	default:
		return ""
	}
}
