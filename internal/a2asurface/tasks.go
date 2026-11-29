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

	"github.com/google/uuid"
)

type taskView struct {
	Task      taskRecord        `json:"task"`
	Attention []attentionRecord `json:"open_attention"`
	Revisions []revisionView    `json:"revisions"`
}

type revisionView struct {
	Revision struct {
		ID        string   `json:"revision_id"`
		Artifacts []string `json:"artifact_ids"`
	} `json:"revision"`
}

func (h *handler) readTask(ctx context.Context, e endpoint, id string) (taskView, string, int) {
	var view taskView
	status, etag := h.callSurface(ctx, e, http.MethodGet, "/tasks/"+id, nil, "", "", &view)
	if status == http.StatusOK {
		if view.Task.ID != id || view.Task.Tenant != e.tenant || view.Task.Agent == nil || view.Task.Agent.ID != e.agent {
			status = http.StatusNotFound
		} else if taskState(view.Task.State) == "" || view.Task.UpdatedAt.IsZero() {
			status = http.StatusBadGateway
		}
	}
	return view, etag, status
}

type a2aTask struct {
	ID        string         `json:"id"`
	ContextID string         `json:"contextId"`
	Status    map[string]any `json:"status"`
	Artifacts []a2aArtifact  `json:"artifacts,omitempty"`
}

type a2aArtifact struct {
	ID    string              `json:"artifactId"`
	Parts []map[string]string `json:"parts"`
}

func (h *handler) taskResult(e endpoint, v taskView) a2aTask {
	t := v.Task
	status := map[string]any{"state": taskState(t.State), "timestamp": t.UpdatedAt.UTC()}
	out := a2aTask{ID: t.ID, ContextID: t.ID, Status: status}
	if len(v.Revisions) != 0 {
		last := v.Revisions[len(v.Revisions)-1].Revision
		if t.State == "ready_for_review" {
			status["message"] = actionMessage(t.ID, last.ID, "Review the result.", map[string]any{"revisionId": last.ID, "taskVersion": t.Version, "action": "review", "choices": []string{"accept", "reject"}})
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
		Push              json.RawMessage `json:"taskPushNotificationConfig"`
	} `json:"configuration"`
	Metadata struct {
		Deadline time.Time `json:"dacPlaneDeadline"`
	} `json:"metadata"`
}

func (h *handler) sendMessage(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	var args sendParams
	if json.Unmarshal(call.Params, &args) != nil || args.Tenant != "" || args.Message.ID == "" ||
		len(args.Message.ID) > 256 || args.Message.Role != "ROLE_USER" || len(args.Message.Parts) == 0 {
		writeRPCError(w, call.ID, -32602, "Invalid message")
		return
	}
	if args.Configuration.Push != nil && string(args.Configuration.Push) != "null" {
		writeRPCError(w, call.ID, -32003, "Push notifications are unavailable")
		return
	}
	if call.Method == "SendStreamingMessage" || !args.Configuration.ReturnImmediately {
		if !h.acquireTaskWait(w) {
			return
		}
		defer h.releaseTaskWait()
	}
	id := args.Message.Task
	if id == "" {
		id = args.Message.Context
	}
	if id != "" {
		if !validID(id) || (args.Message.Context != "" && args.Message.Context != id) {
			writeRPCError(w, call.ID, -32602, "Invalid task and context identifiers")
			return
		}
		if !h.continueTask(w, r, e, call.ID, id, args.Message) {
			return
		}
	} else {
		var parts []string
		for _, p := range args.Message.Parts {
			if p.Text == nil || p.Data != nil || p.Raw != nil || p.URL != nil {
				writeRPCError(w, call.ID, -32005, "New tasks require text parts")
				return
			}
			parts = append(parts, *p.Text)
		}
		deadline := args.Metadata.Deadline
		if deadline.IsZero() {
			messageID, err := uuid.Parse(args.Message.ID)
			if err != nil || messageID.Version() != 7 {
				writeRPCError(w, call.ID, -32602, "Supply dacPlaneDeadline or a UUIDv7 messageId")
				return
			}
			seconds, nanos := messageID.Time().UnixTime()
			deadline = time.Unix(seconds, nanos).Add(time.Hour)
		}
		payload := map[string]any{"agent_id": e.agent, "objective": strings.Join(parts, "\n"), "deadline": deadline.UTC(),
			"acceptance_criteria": []string{"Return a result that addresses the requested work."}, "unit": "tokens", "amount": 100, "ceiling": 1000}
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
		h.streamTask(w, r, e, call.ID, id, false)
		return
	}
	if !args.Configuration.ReturnImmediately {
		h.waitTask(w, r, e, call.ID, id)
		return
	}
	view, _, status := h.readTask(r.Context(), e, id)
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

func (h *handler) listTasks(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	var args struct {
		Tenant    string `json:"tenant"`
		Context   string `json:"contextId"`
		Status    string `json:"status"`
		PageSize  int    `json:"pageSize"`
		PageToken string `json:"pageToken"`
	}
	if len(call.Params) > 0 && json.Unmarshal(call.Params, &args) != nil || args.Tenant != "" || args.PageSize < 0 || args.PageSize > 100 {
		writeRPCError(w, call.ID, -32602, "Invalid parameters")
		return
	}
	tasks := []a2aTask{}
	next := ""
	if args.Context != "" {
		if !validID(args.Context) || args.PageToken != "" {
			writeRPCError(w, call.ID, -32602, "Invalid context or page token")
			return
		}
		v, _, status := h.readTask(r.Context(), e, args.Context)
		if status == http.StatusOK && (args.Status == "" || taskState(v.Task.State) == args.Status) {
			tasks = append(tasks, h.interactiveTask(r.Context(), e, v))
		} else if status != http.StatusOK && status != http.StatusNotFound && status != http.StatusForbidden {
			writeTaskError(w, call.ID, status)
			return
		}
	} else {
		size := args.PageSize
		if size == 0 {
			size = 50
		}
		query := url.Values{"agent": {e.agent}, "limit": {strconv.Itoa(size)}, "cursor": {args.PageToken}}
		var page struct {
			Tasks []taskRecord `json:"tasks"`
			Next  string       `json:"next_cursor"`
		}
		status := h.readSurface(r.Context(), e, "/tasks?"+query.Encode(), &page)
		if status != http.StatusOK {
			writeCommandError(w, call.ID, status)
			return
		}
		next = page.Next
		for _, task := range page.Tasks {
			if task.Tenant != e.tenant || task.Agent == nil || task.Agent.ID != e.agent || !validID(task.ID) {
				continue
			}
			state := taskState(task.State)
			if state != "" && (args.Status == "" || args.Status == state) {
				tasks = append(tasks, h.taskResult(e, taskView{Task: task}))
			}
		}
	}
	writeJSON(w, rpcResponse{Version: "2.0", ID: call.ID, Result: map[string]any{"tasks": tasks, "nextPageToken": next, "pageSize": len(tasks)}})
}

func actionMessage(task, id, text string, data map[string]any) map[string]any {
	return map[string]any{"messageId": id, "role": "ROLE_AGENT", "taskId": task, "contextId": task,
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
