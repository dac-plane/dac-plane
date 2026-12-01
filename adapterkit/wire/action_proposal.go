package wire

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var proposalDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ActionProposal describes an exact action as reported by its provider.
// EvidenceDigest commits to the provider's underlying input. It is never
// replaced by the display fields when hashing the proposal.
type ActionProposal struct {
	Action         string `json:"action"`
	Command        string `json:"command,omitempty"`
	CWD            string `json:"cwd,omitempty"`
	Path           string `json:"path,omitempty"`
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
		if usable(p.Command, 8192) && usable(p.CWD, 4096) && p.Path == "" {
			return nil
		}
	case "fs.write":
		if usable(p.Path, 4096) && p.Command == "" && p.CWD == "" {
			return nil
		}
	}
	return fmt.Errorf("invalid action proposal")
}

// Digest hashes the compact JSON representation of the proposal, with the
// fields in declaration order and empty optional fields omitted.
func (p ActionProposal) Digest() string {
	data, _ := json.Marshal(p)
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}
