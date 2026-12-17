package wire

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	proposalDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	proposalAction = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
)

// maxProposalInput bounds an input proposal so its stored JSON, escapes
// included, stays within the proposal row's limit.
const maxProposalInput = 32768

// ActionProposal describes an exact action as reported by its provider.
// EvidenceDigest commits to the provider's underlying input. It is never
// replaced by the display fields when hashing the proposal.
//
// A process.exec or fs.write proposal shows display fields. Any other action
// shows its exact input as JSON text in Input. EvidenceDigest is then the
// digest of those bytes, and so is the proposal's Digest, so the approval
// binds the input the responder read.
type ActionProposal struct {
	Action         string `json:"action"`
	Command        string `json:"command,omitempty"`
	CWD            string `json:"cwd,omitempty"`
	Path           string `json:"path,omitempty"`
	Input          string `json:"input,omitempty"`
	EvidenceDigest string `json:"evidence_digest"`
}

// Validate checks the supported shapes and bounds their stored text.
func (p ActionProposal) Validate() error {
	usable := func(value string, max int) bool {
		return value != "" && utf8.ValidString(value) &&
			!strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
	}
	if !proposalDigest.MatchString(p.EvidenceDigest) {
		return fmt.Errorf("action proposal requires an evidence digest")
	}
	switch p.Action {
	case "process.exec":
		if usable(p.Command, 8192) && usable(p.CWD, 4096) && p.Path == "" && p.Input == "" {
			return nil
		}
	case "fs.write":
		if usable(p.Path, 4096) && p.Command == "" && p.CWD == "" && p.Input == "" {
			return nil
		}
	default:
		if len(p.Action) <= 128 && proposalAction.MatchString(p.Action) && p.Command == "" && p.CWD == "" && p.Path == "" &&
			p.Input != "" && len(p.Input) <= maxProposalInput && !strings.ContainsRune(p.Input, 0) &&
			json.Valid([]byte(p.Input)) && p.EvidenceDigest == digestOf([]byte(p.Input)) {
			return nil
		}
	}
	return fmt.Errorf("invalid action proposal")
}

// Digest is what the attention request's action digest must equal. For an
// input proposal it is the digest of the input bytes. Otherwise it hashes
// the compact JSON representation of the proposal, with the fields in
// declaration order and empty optional fields omitted.
func (p ActionProposal) Digest() string {
	if p.Input != "" {
		return digestOf([]byte(p.Input))
	}
	data, _ := json.Marshal(p)
	return digestOf(data)
}

func digestOf(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}
