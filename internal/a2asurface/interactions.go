package a2asurface

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type attentionRecord struct {
	ID           string `json:"attention_id"`
	Task         string `json:"task_id"`
	Kind         string `json:"kind"`
	ActionDigest string `json:"action_digest"`
	Version      uint64 `json:"version"`
}

type connectorProposal struct {
	Attention        string          `json:"attention_id"`
	AttentionVersion uint64          `json:"attention_version"`
	Connection       string          `json:"connection_id"`
	Tool             string          `json:"tool"`
	Input            json.RawMessage `json:"input"`
	InputDigest      string          `json:"input_digest"`
}

func (h *handler) proposal(ctx context.Context, e endpoint, a attentionRecord) (connectorProposal, bool) {
	var p connectorProposal
	status := h.readSurface(ctx, e, "/attention/"+a.ID+"/connector-call", &p)
	return p, status == http.StatusOK && p.Attention == a.ID && p.AttentionVersion == a.Version &&
		p.InputDigest != "" && p.InputDigest == a.ActionDigest && p.Tool != "" && validID(p.Connection) && len(p.Input) > 0
}

func (h *handler) interactiveTask(ctx context.Context, e endpoint, v taskView) a2aTask {
	result := h.taskResult(e, v)
	if v.Task.State != "waiting_input" {
		return result
	}
	for _, a := range v.Attention {
		if !validID(a.ID) || a.Task != v.Task.ID {
			continue
		}
		data := map[string]any{"attentionId": a.ID, "attentionVersion": a.Version}
		switch a.Kind {
		case "question":
			var question struct {
				Question json.RawMessage `json:"question"`
				Version  uint64          `json:"attention_version"`
			}
			if h.readSurface(ctx, e, "/attention/"+a.ID+"/question", &question) != http.StatusOK ||
				len(question.Question) == 0 {
				continue
			}
			data["action"] = "answer"
			data["question"] = question.Question
			data["attentionVersion"] = question.Version
			result.Status["message"] = actionMessage(v.Task.ID, result.ContextID, a.ID, "Answer the agent's question.", data)
		case "action_approval":
			data["action"] = "approval"
			data["choices"] = []string{"deny"}
			text := "Review this approval in the Surface API before deciding."
			if proposal, ok := h.proposal(ctx, e, a); ok {
				data["proposal"] = map[string]any{"connectionId": proposal.Connection, "tool": proposal.Tool, "input": proposal.Input}
				data["inputDigest"] = proposal.InputDigest
				data["choices"] = []string{"approve_once", "deny"}
				text = "Review the proposed connector action."
			}
			result.Status["message"] = actionMessage(v.Task.ID, result.ContextID, a.ID, text, data)
		default:
			continue
		}
		break
	}
	return result
}

func (h *handler) continueTask(w http.ResponseWriter, r *http.Request, e endpoint, rpcID json.RawMessage, id string, message incomingMessage) bool {
	v, _, status := h.readTask(r.Context(), e, id)
	if status != http.StatusOK {
		writeTaskError(w, rpcID, status)
		return false
	}
	if message.Context != "" && message.Context != v.contextID() {
		writeRPCError(w, rpcID, -32602, "Task and context identifiers do not match")
		return false
	}
	if len(message.Parts) != 1 {
		writeRPCError(w, rpcID, -32602, "A follow-up requires one structured action")
		return false
	}
	var action struct {
		Action           string              `json:"action"`
		AttentionID      string              `json:"attentionId"`
		AttentionVersion uint64              `json:"attentionVersion"`
		Answers          map[string][]string `json:"answers"`
		Decision         string              `json:"decision"`
		InputDigest      string              `json:"inputDigest"`
		RevisionID       string              `json:"revisionId"`
		TaskVersion      uint64              `json:"taskVersion"`
	}
	part := message.Parts[0]
	if json.Unmarshal(part.Data, &action) != nil || part.Text != nil || part.Raw != nil || part.URL != nil {
		writeRPCError(w, rpcID, -32602, "Invalid structured action")
		return false
	}
	var resource, etag string
	var payload map[string]any
	switch action.Action {
	case "answer", "approval":
		if !validID(action.AttentionID) || action.AttentionVersion == 0 {
			break
		}
		var attention attentionRecord
		status := h.readSurface(r.Context(), e, "/attention/"+action.AttentionID, &attention)
		if status != http.StatusOK {
			writeTaskError(w, rpcID, status)
			return false
		}
		if attention.ID != action.AttentionID || attention.Task != id {
			writeTaskError(w, rpcID, http.StatusNotFound)
			return false
		}
		switch {
		case action.Action == "answer" && attention.Kind == "question":
			digest := answerDigest(action.Answers)
			if digest == "" {
				break
			}
			payload = map[string]any{"kind": "answer", "answer": action.Answers, "answer_digest": digest}
		case action.Action == "approval" && attention.Kind == "action_approval" && action.Decision == "deny":
			payload = map[string]any{"kind": action.Decision}
		case action.Action == "approval" && attention.Kind == "action_approval" && action.Decision == "approve_once":
			if proposal, ok := h.proposal(r.Context(), e, attention); ok && action.InputDigest == proposal.InputDigest {
				payload = map[string]any{"kind": action.Decision}
			}
		}
		resource = "/attention/" + action.AttentionID + "/decisions"
		etag = versionTag(action.AttentionVersion)
	case "review":
		if !validID(action.RevisionID) || action.TaskVersion == 0 || (action.Decision != "accept" && action.Decision != "reject") {
			break
		}
		if !slices.ContainsFunc(v.Revisions, func(rev revisionView) bool { return rev.Revision.ID == action.RevisionID }) {
			break
		}
		resource = "/tasks/" + id + "/reviews"
		etag = versionTag(action.TaskVersion)
		payload = map[string]any{"revision_id": action.RevisionID, "disposition": action.Decision}
	}
	if payload == nil {
		writeRPCError(w, rpcID, -32602, "Action does not match the task")
		return false
	}
	var result json.RawMessage
	status, _ = h.callSurface(r.Context(), e, http.MethodPost, resource, payload, commandKey("reply-"+id, e, message.ID), etag, &result)
	if status != http.StatusCreated {
		writeCommandError(w, rpcID, status)
		return false
	}
	return true
}

func versionTag(version uint64) string { return "\"" + strconv.FormatUint(version, 10) + "\"" }

// Surface API requires the RFC 8785 digest of a map from prompt IDs to one
// string answer each. In this shape only string escaping and key order matter.
func answerDigest(answers map[string][]string) string {
	if len(answers) == 0 {
		return ""
	}
	keys := make([]string, 0, len(answers))
	for key, text := range answers {
		if key == "" || len(text) != 1 || !utf8.ValidString(key) || !utf8.ValidString(text[0]) {
			return ""
		}
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))) })
	var canonical strings.Builder
	canonical.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			canonical.WriteByte(',')
		}
		writeCanonical(&canonical, key)
		canonical.WriteString(":[")
		writeCanonical(&canonical, answers[key][0])
		canonical.WriteByte(']')
	}
	canonical.WriteByte('}')
	hash := sha256.Sum256([]byte(canonical.String()))
	return "sha256:" + hex.EncodeToString(hash[:])
}

func writeCanonical(out *strings.Builder, s string) {
	var encoded strings.Builder
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s)
	text := strings.TrimSuffix(encoded.String(), "\n")
	// Replace Go's additional escaping only for unescaped line separators.
	for i := 0; i < len(text); {
		if text[i] == '\\' && i+1 < len(text) {
			if strings.HasPrefix(text[i:], `\u2028`) {
				out.WriteRune('\u2028')
				i += 6
				continue
			}
			if strings.HasPrefix(text[i:], `\u2029`) {
				out.WriteRune('\u2029')
				i += 6
				continue
			}
			out.WriteByte(text[i])
			out.WriteByte(text[i+1])
			i += 2
			continue
		}
		out.WriteByte(text[i])
		i++
	}
}
