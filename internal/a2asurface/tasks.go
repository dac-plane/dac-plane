package a2asurface

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type taskView struct {
	Task      taskRecord        `json:"task"`
	Context   string            `json:"context_id"`
	Attention []attentionRecord `json:"open_attention"`
	Revisions []revisionView    `json:"revisions"`
	History   []struct {
		ID      string          `json:"id"`
		Kind    string          `json:"kind"`
		Content json.RawMessage `json:"content"`
	} `json:"history"`
}

func (v taskView) contextID() string {
	if v.Context != "" {
		return v.Context
	}
	return v.Task.ID
}

type revisionView struct {
	Revision struct {
		ID        string   `json:"revision_id"`
		Artifacts []string `json:"artifact_ids"`
	} `json:"revision"`
}

// maxHistory is the most interactions one task read returns.
const maxHistory = 10

func (h *handler) readTask(ctx context.Context, e endpoint, id string) (taskView, string, int) {
	return h.readTaskWithHistory(ctx, e, id, 0)
}

func (h *handler) readTaskWithHistory(ctx context.Context, e endpoint, id string, historyLength int) (taskView, string, int) {
	var view taskView
	path := "/tasks/" + id
	if historyLength > 0 {
		historyLength = min(historyLength, maxHistory)
		path += "?history_limit=" + strconv.Itoa(historyLength)
	}
	status, etag := h.callSurface(ctx, e, http.MethodGet, path, nil, "", "", &view)
	if status == http.StatusOK {
		if view.Task.ID != id || view.Task.Tenant != e.tenant || view.Task.Agent == nil || view.Task.Agent.ID != e.agent {
			status = http.StatusNotFound
		} else if taskState(view.Task.State) == "" || view.Task.UpdatedAt.IsZero() || !validID(view.contextID()) {
			status = http.StatusBadGateway
		}
	}
	if len(view.History) > historyLength {
		view.History = view.History[len(view.History)-historyLength:]
	}
	return view, etag, status
}

type a2aTask struct {
	ID        string           `json:"id"`
	ContextID string           `json:"contextId"`
	Status    map[string]any   `json:"status"`
	Artifacts []a2aArtifact    `json:"artifacts,omitempty"`
	History   []map[string]any `json:"history,omitempty"`
}

type a2aArtifact struct {
	ID    string              `json:"artifactId"`
	Parts []map[string]string `json:"parts"`
}

func (h *handler) taskResult(e endpoint, v taskView) a2aTask {
	t := v.Task
	status := map[string]any{"state": taskState(t.State), "timestamp": t.UpdatedAt.UTC()}
	out := a2aTask{ID: t.ID, ContextID: v.contextID(), Status: status}
	for _, item := range v.History {
		if (item.Kind != "brief" && !validID(item.ID)) || item.ID == "" || len(item.ID) > 256 {
			continue
		}
		role := "ROLE_USER"
		part := map[string]any{"data": map[string]any{"kind": item.Kind, "content": item.Content}}
		switch item.Kind {
		case "brief":
			var brief struct{ Objective string }
			if json.Unmarshal(item.Content, &brief) != nil || brief.Objective == "" {
				continue
			}
			part = map[string]any{"text": brief.Objective}
		case "question":
			role = "ROLE_AGENT"
		case "answer", "approval", "review":
		default:
			continue
		}
		out.History = append(out.History, map[string]any{"messageId": item.ID, "taskId": t.ID,
			"contextId": out.ContextID, "role": role, "parts": []map[string]any{part}})
	}
	if len(v.Revisions) != 0 {
		last := v.Revisions[len(v.Revisions)-1].Revision
		if t.State == "ready_for_review" {
			status["message"] = actionMessage(t.ID, out.ContextID, last.ID, "Review the result.", map[string]any{"revisionId": last.ID, "taskVersion": t.Version, "action": "review", "choices": []string{"accept", "reject"}})
		}
		for _, id := range last.Artifacts {
			if validID(id) {
				u := h.public
				u.Path = "/a2a/v1/tenants/" + e.tenant + "/agents/" + e.agent + "/tasks/" + t.ID + "/artifacts/" + id
				out.Artifacts = append(out.Artifacts, a2aArtifact{
					ID: id, Parts: []map[string]string{{"url": u.String()}},
				})
			}
		}
	}
	return out
}

func commandKey(operation string, e endpoint, id string) string {
	digest := sha256.Sum256([]byte(operation + "\x00" + e.agent + "\x00" + id))
	return "a2a-" + hex.EncodeToString(digest[:])
}

type messagePart struct {
	Text *string         `json:"text"`
	Data json.RawMessage `json:"data"`
	Raw  json.RawMessage `json:"raw"`
	URL  json.RawMessage `json:"url"`
}

type incomingMessage struct {
	ID      string        `json:"messageId"`
	Task    string        `json:"taskId"`
	Context string        `json:"contextId"`
	Role    string        `json:"role"`
	Parts   []messagePart `json:"parts"`
}

type sendParams struct {
	Tenant        string          `json:"tenant"`
	Message       incomingMessage `json:"message"`
	Configuration struct {
		ReturnImmediately bool            `json:"returnImmediately"`
		HistoryLength     int             `json:"historyLength"`
		Push              json.RawMessage `json:"taskPushNotificationConfig"`
	} `json:"configuration"`
	Metadata struct {
		Deadline        time.Time `json:"dacPlaneDeadline"`
		ExternalContent bool      `json:"dacPlaneExternalContent"`
	} `json:"metadata"`
}

func (h *handler) sendMessage(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	var args sendParams
	if json.Unmarshal(call.Params, &args) != nil || args.Tenant != "" || args.Message.ID == "" ||
		len(args.Message.ID) > 256 || strings.ContainsRune(args.Message.ID, 0) || args.Message.Role != "ROLE_USER" || len(args.Message.Parts) == 0 || args.Configuration.HistoryLength < 0 {
		writeRPCError(w, call.ID, -32602, "Invalid message")
		return
	}
	if args.Configuration.Push != nil && string(args.Configuration.Push) != "null" {
		writeRPCError(w, call.ID, -32003, "Push notifications are unavailable")
		return
	}
	if call.Method == "SendStreamingMessage" || !args.Configuration.ReturnImmediately {
		if !h.acquireTaskWait(w, e.tenant) {
			return
		}
		defer h.releaseTaskWait(e.tenant)
	}
	id := args.Message.Task
	if args.Message.Context != "" && !validID(args.Message.Context) {
		writeRPCError(w, call.ID, -32602, "Invalid context identifier")
		return
	}
	if id != "" {
		if !validID(id) {
			writeTaskError(w, call.ID, http.StatusNotFound)
			return
		}
		if args.Metadata.ExternalContent {
			// Only a brief's declaration is recorded; refuse instead of dropping it.
			writeRPCError(w, call.ID, -32602, "dacPlaneExternalContent applies only to a new task")
			return
		}
		if !h.continueTask(w, r, e, call.ID, id, args.Message) {
			return
		}
	} else {
		var parts []string
		for _, p := range args.Message.Parts {
			if p.Text == nil || p.Data != nil || p.Raw != nil || p.URL != nil {
				writeRPCError(w, call.ID, -32005, "New tasks require text parts; a reply requires taskId")
				return
			}
			parts = append(parts, *p.Text)
		}
		payload := map[string]any{"agent_id": e.agent, "objective": strings.Join(parts, "\n"), "message_id": args.Message.ID,
			"acceptance_criteria": []string{"Return a result that addresses the requested work."}, "unit": "tokens", "amount": 100, "ceiling": 1000}
		if args.Message.Context != "" {
			payload["context_id"] = args.Message.Context
		}
		if !args.Metadata.Deadline.IsZero() {
			payload["deadline"] = args.Metadata.Deadline.UTC()
		}
		if args.Metadata.ExternalContent {
			payload["external_content"] = true
		}
		var submitted taskView
		status, _ := h.callSurface(r.Context(), e, http.MethodPost, "/tasks", payload, commandKey("send", e, args.Message.ID), "", &submitted)
		if status != http.StatusCreated {
			writeCommandError(w, call.ID, status)
			return
		}
		id = submitted.Task.ID
		if !validID(id) {
			writeRPCError(w, call.ID, -32603, "Invalid submission result")
			return
		}
	}
	if call.Method == "SendStreamingMessage" {
		h.streamTask(w, r, e, call.ID, id, false, args.Configuration.HistoryLength)
		return
	}
	if !args.Configuration.ReturnImmediately {
		h.waitTask(w, r, e, call.ID, id, args.Configuration.HistoryLength)
		return
	}
	view, _, status := h.readTaskWithHistory(r.Context(), e, id, args.Configuration.HistoryLength)
	if status != http.StatusOK {
		writeTaskError(w, call.ID, status)
		return
	}
	writeJSON(w, rpcResponse{Version: "2.0", ID: call.ID, Result: map[string]any{"task": h.interactiveTask(r.Context(), e, view)}})
}

func writeCommandError(w http.ResponseWriter, id json.RawMessage, status int) {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		httpFailure(w, status)
	case http.StatusNotFound:
		writeTaskError(w, id, status)
	case http.StatusBadRequest, http.StatusConflict, http.StatusPreconditionFailed, http.StatusUnprocessableEntity:
		writeRPCError(w, id, -32602, "Surface API rejected the command")
	default:
		writeRPCError(w, id, -32603, "Surface API request failed")
	}
}

func (h *handler) cancelTask(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	id, ok := taskParam(w, call)
	if !ok {
		return
	}
	v, etag, status := h.readTask(r.Context(), e, id)
	if status != http.StatusOK {
		writeTaskError(w, call.ID, status)
		return
	}
	switch v.Task.State {
	case "succeeded", "failed", "rejected":
		writeRPCError(w, call.ID, -32002, "Task cannot be canceled")
		return
	case "cancelling", "cancelled":
	default:
		if etag == "" {
			writeRPCError(w, call.ID, -32603, "Task version unavailable")
			return
		}
		var result json.RawMessage
		status, _ = h.callSurface(r.Context(), e, http.MethodPost, "/tasks/"+id+"/cancel", struct{}{}, commandKey("cancel", e, id+etag), etag, &result)
		if status != http.StatusAccepted && status != http.StatusPreconditionFailed {
			writeCommandError(w, call.ID, status)
			return
		}
		v, _, status = h.readTask(r.Context(), e, id)
		if status != http.StatusOK {
			writeTaskError(w, call.ID, status)
			return
		}
		if v.Task.State != "cancelled" && v.Task.State != "cancelling" {
			writeRPCError(w, call.ID, -32002, "Task cannot be canceled")
			return
		}
	}
	writeJSON(w, rpcResponse{Version: "2.0", ID: call.ID, Result: h.interactiveTask(r.Context(), e, v)})
}

func taskParam(w http.ResponseWriter, call rpcRequest) (string, bool) {
	var args struct {
		ID     string `json:"id"`
		Tenant string `json:"tenant"`
	}
	if json.Unmarshal(call.Params, &args) != nil || args.Tenant != "" || args.ID == "" {
		writeRPCError(w, call.ID, -32602, "Invalid parameters")
		return "", false
	}
	if !validID(args.ID) {
		writeTaskError(w, call.ID, http.StatusNotFound)
		return "", false
	}
	return args.ID, true
}

type listTaskParams struct {
	Tenant               string    `json:"tenant"`
	Context              string    `json:"contextId"`
	Status               string    `json:"status"`
	PageSize             *int      `json:"pageSize"`
	PageToken            string    `json:"pageToken"`
	HistoryLength        int       `json:"historyLength"`
	StatusTimestampAfter time.Time `json:"statusTimestampAfter"`
	IncludeArtifacts     bool      `json:"includeArtifacts"`
}

type listedTask struct {
	a2aTask
	Artifacts *[]a2aArtifact `json:"artifacts,omitempty"`
}

func listEntry(task a2aTask, includeArtifacts bool) listedTask {
	entry := listedTask{a2aTask: task}
	if includeArtifacts {
		artifacts := task.Artifacts
		if artifacts == nil {
			artifacts = []a2aArtifact{}
		}
		entry.Artifacts = &artifacts
	}
	return entry
}

func listStates(status string) ([]string, bool) {
	switch status {
	case "", "TASK_STATE_AUTH_REQUIRED":
		return nil, true
	case "TASK_STATE_SUBMITTED":
		return []string{"draft", "queued"}, true
	case "TASK_STATE_WORKING":
		return []string{"running", "verifying", "cancelling"}, true
	case "TASK_STATE_INPUT_REQUIRED":
		return []string{"waiting_input", "ready_for_review"}, true
	case "TASK_STATE_COMPLETED":
		return []string{"succeeded"}, true
	case "TASK_STATE_FAILED":
		return []string{"failed"}, true
	case "TASK_STATE_REJECTED":
		return []string{"rejected"}, true
	case "TASK_STATE_CANCELED":
		return []string{"cancelled"}, true
	default:
		return nil, false
	}
}

func (h *handler) listTasks(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	var args listTaskParams
	if (len(call.Params) > 0 && json.Unmarshal(call.Params, &args) != nil) || args.Tenant != "" || args.HistoryLength < 0 ||
		(args.Context != "" && !validID(args.Context)) {
		writeRPCError(w, call.ID, -32602, "Invalid parameters")
		return
	}
	states, valid := listStates(args.Status)
	size := 50
	if args.PageSize != nil {
		size = *args.PageSize
	}
	if !valid || size < 1 || size > 100 {
		writeRPCError(w, call.ID, -32602, "Invalid status or page size")
		return
	}
	// Bound the upstream work and response size when each entry needs a view.
	if args.HistoryLength > 0 {
		size = min(size, 10)
	} else if args.IncludeArtifacts || args.Context != "" {
		size = min(size, 20)
	}
	tasks := []listedTask{}
	next := ""
	var total int64
	if args.Status == "TASK_STATE_AUTH_REQUIRED" {
		// dac-plane has no state authorised by a later authentication step.
	} else {
		query := url.Values{"agent": {e.agent}, "limit": {strconv.Itoa(size)}, "cursor": {args.PageToken},
			"state": states, "include_total": {"true"}, "include_contexts": {"true"}}
		if args.Context != "" {
			query.Set("context", args.Context)
		}
		if !args.StatusTimestampAfter.IsZero() {
			query.Set("updated_after", args.StatusTimestampAfter.UTC().Format(time.RFC3339Nano))
		}
		var page struct {
			Tasks    []taskRecord      `json:"tasks"`
			Next     string            `json:"next_cursor"`
			Total    *int64            `json:"total"`
			Contexts map[string]string `json:"contexts"`
		}
		status := h.readSurface(r.Context(), e, "/tasks?"+query.Encode(), &page)
		if status != http.StatusOK {
			writeCommandError(w, call.ID, status)
			return
		}
		if page.Total == nil {
			writeRPCError(w, call.ID, -32603, "Surface API did not return a task count")
			return
		}
		next, total = page.Next, *page.Total
		for _, task := range page.Tasks {
			if task.Tenant != e.tenant || task.Agent == nil || task.Agent.ID != e.agent || !validID(task.ID) || taskState(task.State) == "" {
				writeRPCError(w, call.ID, -32603, "Surface API returned an invalid task page")
				return
			}
			view := taskView{Task: task, Context: page.Contexts[task.ID]}
			if !validID(view.contextID()) || (args.Context != "" && view.contextID() != args.Context) {
				writeRPCError(w, call.ID, -32603, "Surface API returned an invalid task context")
				return
			}
			if args.IncludeArtifacts || args.HistoryLength > 0 || args.Context != "" {
				var status int
				view, _, status = h.readTaskWithHistory(r.Context(), e, task.ID, args.HistoryLength)
				if status != http.StatusOK {
					writeTaskError(w, call.ID, status)
					return
				}
				if (args.Status != "" && taskState(view.Task.State) != args.Status) || view.Task.UpdatedAt.Before(args.StatusTimestampAfter) {
					continue
				}
			}
			if args.Context != "" {
				tasks = append(tasks, listEntry(h.interactiveTask(r.Context(), e, view), args.IncludeArtifacts))
			} else {
				tasks = append(tasks, listEntry(h.taskResult(e, view), args.IncludeArtifacts))
			}
		}
	}
	writeJSON(w, rpcResponse{Version: "2.0", ID: call.ID, Result: map[string]any{"tasks": tasks, "nextPageToken": next, "pageSize": size, "totalSize": total}})
}

func actionMessage(task, contextID, id, text string, data map[string]any) map[string]any {
	return map[string]any{"messageId": id, "role": "ROLE_AGENT", "taskId": task, "contextId": contextID,
		"parts": []map[string]any{{"text": text}, {"data": data}}}
}

func eventData(w http.ResponseWriter, id json.RawMessage, result any) bool {
	var payload, err = json.Marshal(rpcResponse{Version: "2.0", ID: id, Result: result})
	if err != nil {
		return false
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
	return err == nil && http.NewResponseController(w).Flush() == nil
}
