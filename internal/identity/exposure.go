package identity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// ExposureMode is what an exposure rule does when it matches (ADR-0036).
type ExposureMode string

const (
	// ExposureMonitor changes no decision and records what the others would do.
	ExposureMonitor ExposureMode = "monitor"
	// ExposureAsk turns an always into an approval.
	ExposureAsk ExposureMode = "ask"
	// ExposureDeny refuses the call.
	ExposureDeny ExposureMode = "deny"
)

// ExposureModes lists every ExposureMode.
func ExposureModes() []ExposureMode {
	return []ExposureMode{ExposureMonitor, ExposureAsk, ExposureDeny}
}

// ExposureChannel names a source of unknown exposure: a way into an attempt
// that dac-plane cannot see.
type ExposureChannel string

const (
	ChannelBrief              ExposureChannel = "brief"
	ChannelSandboxReads       ExposureChannel = "sandbox_reads"
	ChannelHostedModelTools   ExposureChannel = "hosted_model_tools"
	ChannelLocalExecution     ExposureChannel = "local_execution"
	ChannelHostEgress         ExposureChannel = "host_egress"
	ChannelEnvironmentNetwork ExposureChannel = "environment_network"
	// ChannelBeforeRecording marks an attempt that started before recording
	// began. What it received then could have come through any channel, so it
	// matches every on_unknown rule and cannot be listed in a filter.
	ChannelBeforeRecording ExposureChannel = "before_recording"
)

// ExposureChannels lists the channels an on_unknown rule can be limited to.
func ExposureChannels() []ExposureChannel {
	return []ExposureChannel{ChannelBrief, ChannelSandboxReads, ChannelHostedModelTools, ChannelLocalExecution, ChannelHostEgress, ChannelEnvironmentNetwork}
}

// ChannelEvidence is what backs an operator's statement that a channel is
// closed.
type ChannelEvidence string

const (
	// EvidenceDeclared is the operator's word alone.
	EvidenceDeclared ChannelEvidence = "declared"
	// EvidenceProbed is a passed qualification probe of the channel.
	EvidenceProbed ChannelEvidence = "probed"
)

// ClosedChannels are the channels an operator states are closed, each with its
// evidence. The statement alone closes none of them (ADR-0036).
type ClosedChannels map[ExposureChannel]ChannelEvidence

// Validate reports whether every channel can be stated closed. The brief's
// authorship and sandbox reads are never closed.
func (c ClosedChannels) Validate() error {
	for channel, evidence := range c {
		switch channel {
		case ChannelHostedModelTools, ChannelLocalExecution, ChannelHostEgress, ChannelEnvironmentNetwork:
		default:
			return fmt.Errorf("%w: channel %q cannot be stated closed", ErrInvalid, channel)
		}
		if evidence != EvidenceDeclared && evidence != EvidenceProbed {
			return fmt.Errorf("%w: unknown evidence %q for channel %q", ErrInvalid, evidence, channel)
		}
	}
	return nil
}

// ExposureRule is a tenant's answer, for one action class, to what an attempt
// has been exposed to. An absent mode is monitor. UnknownChannels limits
// OnUnknown to those channels; absent, it matches every one.
type ExposureRule struct {
	OnObserved      ExposureMode      `json:"on_observed,omitempty"`
	OnUnknown       ExposureMode      `json:"on_unknown,omitempty"`
	UnknownChannels []ExposureChannel `json:"unknown_channels,omitzero"`
}

// UnmarshalJSON refuses a null rule or field and an empty mode, as the policy
// schema does. Read as absent, either would quietly become monitor.
func (r *ExposureRule) UnmarshalJSON(data []byte) error {
	type plain ExposureRule
	return decodeExposure(data, (*plain)(r))
}

// Validate reports whether the modes and channels are known.
func (r ExposureRule) Validate() error {
	for _, mode := range []ExposureMode{r.OnObserved, r.OnUnknown} {
		if mode != "" && !slices.Contains(ExposureModes(), mode) {
			return fmt.Errorf("%w: unknown exposure mode", ErrInvalid)
		}
	}
	// An empty list could be read as every channel or as none.
	if r.UnknownChannels != nil && len(r.UnknownChannels) == 0 {
		return fmt.Errorf("%w: leave unknown_channels out to match every channel", ErrInvalid)
	}
	for i, channel := range r.UnknownChannels {
		if !slices.Contains(ExposureChannels(), channel) || slices.Contains(r.UnknownChannels[:i], channel) {
			return fmt.Errorf("%w: unknown or repeated exposure channel", ErrInvalid)
		}
	}
	return nil
}

// ExposureRules are the part of a tenant's policy that reads an attempt's
// exposure. Reads lists the action classes the tenant accepts as reads.
type ExposureRules struct {
	Actions map[ActionClass]ExposureRule `json:"actions,omitempty"`
	Reads   []ActionClass                `json:"reads,omitempty"`
}

// UnmarshalJSON refuses null rules and fields, as the policy schema does.
func (r *ExposureRules) UnmarshalJSON(data []byte) error {
	type plain ExposureRules
	return decodeExposure(data, (*plain)(r))
}

// decodeExposure decodes an object of known fields, none of them null or an
// empty string.
func decodeExposure(data []byte, target any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil {
		return fmt.Errorf("%w: exposure rules cannot be null", ErrInvalid)
	}
	for name, value := range fields {
		if text := string(value); text == "null" || text == `""` {
			return fmt.Errorf("%w: exposure field %q has no value; leave it out for its default", ErrInvalid, name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// IsZero reports whether the rules change and name nothing.
func (r ExposureRules) IsZero() bool { return len(r.Actions) == 0 && len(r.Reads) == 0 }

// Equal reports whether both hold the same rules, lists in the same order.
func (r ExposureRules) Equal(other ExposureRules) bool {
	return slices.Equal(r.Reads, other.Reads) && maps.EqualFunc(r.Actions, other.Actions, func(a, b ExposureRule) bool {
		return a.OnObserved == b.OnObserved && a.OnUnknown == b.OnUnknown && slices.Equal(a.UnknownChannels, b.UnknownChannels)
	})
}

// Validate reports whether every rule is well formed.
func (r ExposureRules) Validate() error {
	for action, rule := range r.Actions {
		if err := action.Validate(); err != nil {
			return err
		}
		if err := rule.Validate(); err != nil {
			return err
		}
	}
	for i, action := range r.Reads {
		if err := action.Validate(); err != nil {
			return err
		}
		if slices.Contains(r.Reads[:i], action) {
			return fmt.Errorf("%w: repeated read action class", ErrInvalid)
		}
	}
	return nil
}

// ExposureReading is what a decision reads of an attempt's exposure, and
// whether the connector declares the called tool read_only.
type ExposureReading struct {
	Observed bool
	Unknown  []ExposureChannel
	ReadOnly bool
}

// ExposureRuleResult is how one rule came out. IfAsk and IfDeny are the
// permission each enforcing mode would have produced, whatever the mode, so a
// tenant can see what a rule would do before enforcing it.
type ExposureRuleResult struct {
	Mode     ExposureMode      `json:"mode"`
	Channels []ExposureChannel `json:"channels,omitempty"`
	Matched  bool              `json:"matched"`
	IfAsk    Permission        `json:"if_ask"`
	IfDeny   Permission        `json:"if_deny"`
}

// Asks reports whether the rule asked for approval.
func (r ExposureRuleResult) Asks() bool { return r.Matched && r.Mode == ExposureAsk }

func (r ExposureRuleResult) permission(without Permission) Permission {
	switch r.Mode {
	case ExposureAsk:
		return r.IfAsk
	case ExposureDeny:
		return r.IfDeny
	}
	return without
}

// ExposureDecision is the evidence of one evaluation of the exposure rules:
// with the exposure the decision read, it can be recomputed. Without is the
// permission the existing checks produced and With the one after the rules.
type ExposureDecision struct {
	PolicyGeneration uint64             `json:"policy_generation"`
	ReadOnly         bool               `json:"read_only"`
	ListedRead       bool               `json:"listed_read"`
	OnObserved       ExposureRuleResult `json:"on_observed"`
	OnUnknown        ExposureRuleResult `json:"on_unknown"`
	Without          Permission         `json:"without"`
	With             Permission         `json:"with"`
}

// DecideExposure applies the tenant's exposure rules for action to without,
// the permission the existing checks produced. The result is never above it.
// Only on_unknown exempts a read, and only when the connector and the policy
// both call it one.
func (p Policy) DecideExposure(action ActionClass, without Permission, reading ExposureReading) ExposureDecision {
	rule := p.Exposure.Actions[action]
	d := ExposureDecision{PolicyGeneration: p.Generation, ReadOnly: reading.ReadOnly, ListedRead: slices.Contains(p.Exposure.Reads, action), Without: without}
	d.OnObserved = ruleResult(rule.OnObserved, reading.Observed, without)
	unknown := slices.ContainsFunc(reading.Unknown, rule.matchesChannel)
	d.OnUnknown = ruleResult(rule.OnUnknown, unknown && !(d.ReadOnly && d.ListedRead), without)
	d.OnUnknown.Channels = rule.UnknownChannels
	d.With = lower(d.OnObserved.permission(without), d.OnUnknown.permission(without))
	return d
}

func (r ExposureRule) matchesChannel(channel ExposureChannel) bool {
	return len(r.UnknownChannels) == 0 || channel == ChannelBeforeRecording || slices.Contains(r.UnknownChannels, channel)
}

// MatchesChannel reports whether the rule that produced r covers channel.
func (r ExposureRuleResult) MatchesChannel(channel ExposureChannel) bool {
	return ExposureRule{UnknownChannels: r.Channels}.matchesChannel(channel)
}

func ruleResult(mode ExposureMode, matched bool, without Permission) ExposureRuleResult {
	if mode == "" {
		mode = ExposureMonitor
	}
	r := ExposureRuleResult{Mode: mode, Matched: matched, IfAsk: without, IfDeny: without}
	if matched {
		r.IfAsk, r.IfDeny = lower(without, PermissionAsk), PermissionNever
	}
	return r
}

func lower(a, b Permission) Permission { return Permissions()[min(a.rank(), b.rank())] }
