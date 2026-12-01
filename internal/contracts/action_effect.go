package contracts

import (
	"fmt"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
)

// ActionEffect adds displayable evidence to a preceding attention request.
// Older peers treat tool.effect as progress and still see attention.requested.
type ActionEffect struct {
	NativeRef string              `json:"native_ref"`
	Proposal  wire.ActionProposal `json:"proposal"`
}

func (e ActionEffect) Validate() error {
	if !validRef(e.NativeRef) {
		return fmt.Errorf("%w: tool.effect requires a native reference", ErrInvalid)
	}
	if err := e.Proposal.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}
