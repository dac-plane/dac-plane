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
	case "SendMessage", "SendStreamingMessage":
		h.sendMessage(w, r, e, call)
	case "SubscribeToTask":
		h.subscribe(w, r, e, call)
	case "CancelTask":
		h.cancelTask(w, r, e, call)
	case "ListTasks":
		h.listTasks(w, r, e, call)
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
	Version   uint64    `json:"version"`
	Agent     *struct {
		ID string `json:"agent_id"`
	} `json:"agent"`
}

func (h *handler) getTask(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	var args struct {
		ID            string `json:"id"`
		Tenant        string `json:"tenant"`
		HistoryLength int    `json:"historyLength"`
	}
	if json.Unmarshal(call.Params, &args) != nil || args.ID == "" || args.Tenant != "" || args.HistoryLength < 0 {
		writeRPCError(w, call.ID, -32602, "Invalid parameters")
		return
	}
	if !validID(args.ID) {
		writeRPCError(w, call.ID, -32001, "Task not found")
		return
	}
	view, _, status := h.readTaskWithHistory(r.Context(), e, args.ID, args.HistoryLength)
	if status != http.StatusOK {
		writeTaskError(w, call.ID, status)
		return
	}
	writeJSON(w, rpcResponse{Version: "2.0", ID: call.ID, Result: h.interactiveTask(r.Context(), e, view)})
}

func writeTaskError(w http.ResponseWriter, id json.RawMessage, status int) {
	switch status {
	case http.StatusNotFound, http.StatusForbidden:
		writeRPCError(w, id, -32001, "Task not found")
	case http.StatusUnauthorized:
		httpFailure(w, status)
	default:
		writeRPCError(w, id, -32603, "Surface API request failed")
	}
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
