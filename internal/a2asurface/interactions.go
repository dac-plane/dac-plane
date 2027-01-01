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
	ID           string        `json:"attention_id"`
	Task         string        `json:"task_id"`
	Kind         string        `json:"kind"`
	State        string        `json:"state"`
	ActionDigest string        `json:"action_digest"`
	Scope        approvalScope `json:"scope"`
	Version      uint64        `json:"version"`
	Decision     string        `json:"decision_id"`
}

type connectorProposal struct {
	Attention        string          `json:"attention_id"`
	AttentionVersion uint64          `json:"attention_version"`
	Connection       string          `json:"connection_id"`
	Tool             string          `json:"tool"`
	Input            json.RawMessage `json:"input"`
	InputDigest      string          `json:"input_digest"`
	ExposureReasons  []struct {
		Level      string `json:"level"`
		Channel    string `json:"channel"`
		Connection string `json:"connection_id"`
		Tool       string `json:"tool"`
		Operation  string `json:"operation_id"`
	} `json:"exposure_reasons"`
}

// exposureReasons are the sources behind an approval a tenant exposure rule
// asked for, in the field style of the A2A data parts.
func (p connectorProposal) exposureReasons() []map[string]string {
	var out []map[string]string
	for _, r := range p.ExposureReasons {
		reason := map[string]string{"level": r.Level}
		if r.Channel != "" {
			reason["channel"] = r.Channel
		}
		if r.Operation != "" {
			reason["connectionId"], reason["tool"], reason["operationId"] = r.Connection, r.Tool, r.Operation
		}
		out = append(out, reason)
	}
	return out
}

func (h *handler) connectorProposal(ctx context.Context, e endpoint, a attentionRecord) (connectorProposal, bool) {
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
			if a.State != "pending" {
				continue
			}
			data["action"] = "approval"
			data["choices"] = []string{"deny"}
			text := "Review this approval in the Surface API before deciding."
			switch proposal, status := h.actionProposal(ctx, e, a); status {
			case http.StatusOK:
				data["proposal"] = proposal.Proposal
				data["scope"] = proposal.Scope
				data["actionDigest"] = proposal.ActionDigest
				data["choices"] = []string{"approve_once", "deny"}
				text = "Review the proposed runtime action."
			case http.StatusNotFound:
				if connector, ok := h.connectorProposal(ctx, e, a); ok {
					data["proposal"] = map[string]any{"connectionId": connector.Connection, "tool": connector.Tool, "input": connector.Input}
					data["inputDigest"] = connector.InputDigest
					data["choices"] = []string{"approve_once", "deny"}
					text = "Review the proposed connector action."
					if reasons := connector.exposureReasons(); reasons != nil {
						data["exposureReasons"] = reasons
						text += " Your organization's policy asks for this approval because of content that may have reached the agent."
					}
				}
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
	if len(message.Parts) != 1 {
		writeRPCError(w, rpcID, -32602, "A follow-up requires one text answer or structured action")
		return false
	}
	part := message.Parts[0]
	text := part.Text != nil && part.Data == nil && part.Raw == nil && part.URL == nil
	history := 0
	if text {
		// A retried text answer is recognised from the recorded interactions.
		history = maxHistory
	}
	v, _, status := h.readTaskWithHistory(r.Context(), e, id, history)
	if status != http.StatusOK {
		writeTaskError(w, rpcID, status)
		return false
	}
	if message.Context != "" && message.Context != v.contextID() {
		writeRPCError(w, rpcID, -32602, "Task and context identifiers do not match")
		return false
	}
	if text {
		return h.answerInText(w, r, e, rpcID, v, message.ID, *part.Text)
	}
	var action struct {
		approvalConfirmation
		Action           string              `json:"action"`
		AttentionID      string              `json:"attentionId"`
		AttentionVersion uint64              `json:"attentionVersion"`
		Answers          map[string][]string `json:"answers"`
		Decision         string              `json:"decision"`
		RevisionID       string              `json:"revisionId"`
		TaskVersion      uint64              `json:"taskVersion"`
	}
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
		case action.Action == "approval" && attention.Kind == "action_approval":
			if h.matchesApproval(r.Context(), e, attention, action.AttentionVersion, action.Decision, action.approvalConfirmation) {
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

// answerInText records text as the answer to the task's single open question
// (ADR-0030). Approvals and reviews take their structured action only, so text
// never grants permission or accepts a result.
func (h *handler) answerInText(w http.ResponseWriter, r *http.Request, e endpoint, rpcID json.RawMessage, v taskView, messageID, text string) bool {
	var questions []attentionRecord
	for _, a := range v.Attention {
		// An answered question stays listed until the runtime consumes it.
		if a.Kind == "question" && a.State == "pending" && a.Task == v.Task.ID && validID(a.ID) {
			questions = append(questions, a)
		}
	}
	if len(questions) == 0 && lastAnswerIs(v, text) {
		// The answer is already recorded, so a retry changes nothing.
		return true
	}
	if len(questions) != 1 {
		writeRPCError(w, rpcID, -32602, "A text reply answers a task's single open question; send a structured action")
		return false
	}
	var read struct {
		Question struct {
			Prompts []struct {
				ID string `json:"id"`
			} `json:"prompts"`
		} `json:"question"`
	}
	if status := h.readSurface(r.Context(), e, "/attention/"+questions[0].ID+"/question", &read); status != http.StatusOK {
		writeTaskError(w, rpcID, status)
		return false
	}
	if len(read.Question.Prompts) != 1 {
		writeRPCError(w, rpcID, -32602, "This question has several prompts; send a structured answer")
		return false
	}
	answers := map[string][]string{read.Question.Prompts[0].ID: {text}}
	digest := answerDigest(answers)
	if digest == "" {
		writeRPCError(w, rpcID, -32602, "Invalid answer text")
		return false
	}
	// The key comes from the task and message, so the Surface API refuses a
	// reused message identifier on a later question.
	var result json.RawMessage
	status, _ := h.callSurface(r.Context(), e, http.MethodPost, "/attention/"+questions[0].ID+"/decisions",
		map[string]any{"kind": "answer", "answer": answers, "answer_digest": digest},
		commandKey("reply-"+v.Task.ID, e, messageID), versionTag(questions[0].Version), &result)
	if status != http.StatusCreated {
		writeCommandError(w, rpcID, status)
		return false
	}
	return true
}

// lastAnswerIs reports whether the task's latest recorded answer is text alone.
func lastAnswerIs(v taskView, text string) bool {
	for i := len(v.History) - 1; i >= 0; i-- {
		if v.History[i].Kind != "answer" {
			continue
		}
		var recorded struct {
			Answers map[string][]string `json:"answers"`
		}
		if json.Unmarshal(v.History[i].Content, &recorded) != nil || len(recorded.Answers) != 1 {
			return false
		}
		for _, answer := range recorded.Answers {
			return len(answer) == 1 && answer[0] == text
		}
	}
	return false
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
