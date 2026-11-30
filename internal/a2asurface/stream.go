package a2asurface

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (h *handler) subscribe(w http.ResponseWriter, r *http.Request, e endpoint, call rpcRequest) {
	id, ok := taskParam(w, call)
	if ok && h.acquireTaskWait(w, e.tenant) {
		defer h.releaseTaskWait(e.tenant)
		h.streamTask(w, r, e, call.ID, id, true, 0)
	}
}

// The shared pool bounds upstream polling across streams and blocking sends,
// and caps any one tenant's share so it cannot starve the others.
func (h *handler) acquireTaskWait(w http.ResponseWriter, tenant string) bool {
	if !h.pool.tryAcquire(tenant) {
		w.Header().Set("Retry-After", "1")
		httpFailure(w, http.StatusTooManyRequests)
		return false
	}
	return true
}

func (h *handler) releaseTaskWait(tenant string) { h.pool.release(tenant) }

func interrupted(state string) bool {
	switch state {
	case "waiting_input", "ready_for_review", "succeeded", "failed", "cancelled", "rejected":
		return true
	default:
		return false
	}
}

func terminal(state string) bool {
	return interrupted(state) && state != "waiting_input" && state != "ready_for_review"
}

func (h *handler) streamTask(w http.ResponseWriter, r *http.Request, e endpoint, id json.RawMessage, task string, subscribe bool, historyLength int) {
	v, _, status := h.readTaskWithHistory(r.Context(), e, task, historyLength)
	if status != http.StatusOK {
		writeTaskError(w, id, status)
		return
	}
	if subscribe && terminal(v.Task.State) {
		writeRPCError(w, id, -32004, "Task is terminal")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Second))
	initial := h.interactiveTask(r.Context(), e, v)
	if !eventData(w, id, map[string]any{"task": initial}) || interrupted(v.Task.State) {
		return
	}
	sent := map[string]bool{}
	for _, artifact := range initial.Artifacts {
		sent[artifact.ID] = true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	h.followTask(ctx, e, task, r.Header.Get("Last-Event-ID"), 0, func(v taskView, cursor string) bool {
		next := h.interactiveTask(ctx, e, v)
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		for _, artifact := range next.Artifacts {
			if sent[artifact.ID] {
				continue
			}
			if !eventData(w, id, map[string]any{"artifactUpdate": map[string]any{
				"taskId": task, "contextId": next.ContextID, "artifact": artifact, "lastChunk": true,
			}}) {
				return false
			}
			sent[artifact.ID] = true
		}
		if cursor != "" && !strings.ContainsAny(cursor, "\r\n") {
			if _, err := io.WriteString(w, "id: "+cursor+"\n"); err != nil {
				return false
			}
		}
		return eventData(w, id, map[string]any{"statusUpdate": map[string]any{
			"taskId": task, "contextId": next.ContextID, "status": next.Status,
		}}) && !interrupted(v.Task.State)
	})
}

func (h *handler) waitTask(w http.ResponseWriter, r *http.Request, e endpoint, id json.RawMessage, task string, historyLength int) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	view, _, status := h.readTaskWithHistory(ctx, e, task, historyLength)
	if status != http.StatusOK {
		writeTaskError(w, id, status)
		return
	}
	if !interrupted(view.Task.State) {
		h.followTask(ctx, e, task, "", historyLength, func(v taskView, _ string) bool { view = v; return !interrupted(v.Task.State) })
	}
	// Return the latest snapshot even when the task is still running, so the
	// caller keeps a task reference to poll or subscribe to.
	writeJSON(w, rpcResponse{Version: "2.0", ID: id, Result: map[string]any{"task": h.interactiveTask(r.Context(), e, view)}})
}

func (h *handler) followTask(ctx context.Context, e endpoint, task, cursor string, historyLength int, emit func(taskView, string) bool) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var page struct {
			Events []json.RawMessage `json:"events"`
			Next   string            `json:"next_cursor"`
			Reset  bool              `json:"reset"`
		}
		query := url.Values{"after": {cursor}}
		status := h.readSurface(ctx, e, "/tasks/"+task+"/events?"+query.Encode(), &page)
		if status != http.StatusOK {
			return
		}
		if page.Next != "" {
			cursor = page.Next
		}
		if !page.Reset && len(page.Events) == 0 {
			continue
		}
		v, _, status := h.readTaskWithHistory(ctx, e, task, historyLength)
		if status != http.StatusOK || !emit(v, cursor) {
			return
		}
	}
}

func (h *handler) artifact(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	e, _, status := h.activeAgent(r)
	if status != http.StatusOK {
		httpFailure(w, status)
		return
	}
	task, id := r.PathValue("task"), r.PathValue("artifact")
	if !validID(task) || !validID(id) {
		httpFailure(w, http.StatusNotFound)
		return
	}
	_, _, status = h.readTask(r.Context(), e, task)
	if status != http.StatusOK {
		httpFailure(w, status)
		return
	}
	u := h.surface
	u.Path = "/v1/tenants/" + e.tenant + "/tasks/" + task + "/artifacts/" + id + "/content"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	if err != nil {
		httpFailure(w, http.StatusBadGateway)
		return
	}
	req.Header.Set("Authorization", e.authorization)
	res, err := h.client.Do(req)
	if err != nil {
		httpFailure(w, http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			httpFailure(w, http.StatusBadGateway)
			return
		}
		httpFailure(w, res.StatusCode)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+id+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if value := res.Header.Get("Content-Length"); value != "" {
		w.Header().Set("Content-Length", value)
	}
	if _, err := io.Copy(w, res.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}
