package identity

import (
	"errors"
	"slices"
	"testing"
)

const exposedAction ActionClass = "connector.create_comment"

func exposurePolicy(rule ExposureRule, reads ...ActionClass) Policy {
	return Policy{Generation: 3, Exposure: ExposureRules{Actions: map[ActionClass]ExposureRule{exposedAction: rule}, Reads: reads}}
}

// TestExposureRulesOnlyKeepOrLower walks every permission, mode pair and
// exposure: no combination raises the result, a never stays never, and
// monitoring alone changes nothing (ADR-0036).
func TestExposureRulesOnlyKeepOrLower(t *testing.T) {
	modes := append(ExposureModes(), "")
	for _, without := range Permissions() {
		for _, onObserved := range modes {
			for _, onUnknown := range modes {
				for _, reading := range []ExposureReading{{}, {Observed: true}, {Unknown: []ExposureChannel{ChannelBrief}}, {Observed: true, Unknown: []ExposureChannel{ChannelBrief}}} {
					d := exposurePolicy(ExposureRule{OnObserved: onObserved, OnUnknown: onUnknown}).DecideExposure(exposedAction, without, reading)
					want := without
					for _, rule := range []struct {
						mode    ExposureMode
						matched bool
					}{{onObserved, reading.Observed}, {onUnknown, len(reading.Unknown) > 0}} {
						if !rule.matched {
							continue
						}
						if rule.mode == ExposureDeny {
							want = PermissionNever
						} else if rule.mode == ExposureAsk && want == PermissionAlways {
							want = PermissionAsk
						}
					}
					if d.With != want || d.Without != without || d.With.rank() > without.rank() || d.PolicyGeneration != 3 {
						t.Fatalf("%s with %q/%q on %+v = %+v, want %s", without, onObserved, onUnknown, reading, d, want)
					}
				}
			}
		}
	}
}

func TestExposureMonitorRecordsWhatEnforcingWouldDo(t *testing.T) {
	d := Policy{Generation: 1}.DecideExposure(exposedAction, PermissionAlways, ExposureReading{Observed: true})
	if r := d.OnObserved; d.With != PermissionAlways || r.Mode != ExposureMonitor || !r.Matched || r.IfAsk != PermissionAsk || r.IfDeny != PermissionNever {
		t.Fatalf("monitored decision = %+v", d)
	}
}

// TestExposureReadExemptionNeedsBothParties covers the read list: a read is
// exempt from on_unknown only, and only when connector and policy agree.
func TestExposureReadExemptionNeedsBothParties(t *testing.T) {
	rule := ExposureRule{OnObserved: ExposureDeny, OnUnknown: ExposureAsk}
	unknown := ExposureReading{Unknown: []ExposureChannel{ChannelHostEgress}}
	readOnly := unknown
	readOnly.ReadOnly = true
	for name, c := range map[string]struct {
		policy  Policy
		reading ExposureReading
		want    Permission
	}{
		"neither":   {exposurePolicy(rule), unknown, PermissionAsk},
		"connector": {exposurePolicy(rule), readOnly, PermissionAsk},
		"policy":    {exposurePolicy(rule, exposedAction), unknown, PermissionAsk},
		"both":      {exposurePolicy(rule, exposedAction), readOnly, PermissionAlways},
		"observed":  {exposurePolicy(rule, exposedAction), ExposureReading{Observed: true, ReadOnly: true}, PermissionNever},
	} {
		if d := c.policy.DecideExposure(exposedAction, PermissionAlways, c.reading); d.With != c.want {
			t.Errorf("%s: %+v, want %s", name, d, c.want)
		}
	}
}

func TestExposureChannelFilter(t *testing.T) {
	policy := exposurePolicy(ExposureRule{OnUnknown: ExposureDeny, UnknownChannels: []ExposureChannel{ChannelHostEgress}})
	for channel, want := range map[ExposureChannel]Permission{
		ChannelHostEgress: PermissionNever, ChannelBrief: PermissionAlways, ChannelSandboxReads: PermissionAlways,
		// What arrived before recording could have come through any channel.
		ChannelBeforeRecording: PermissionNever,
	} {
		if d := policy.DecideExposure(exposedAction, PermissionAlways, ExposureReading{Unknown: []ExposureChannel{channel}}); d.With != want {
			t.Errorf("%s = %+v, want %s", channel, d, want)
		}
	}
}

func TestExposureRulesValidateAndCompare(t *testing.T) {
	valid := exposurePolicy(ExposureRule{OnObserved: ExposureAsk, UnknownChannels: ExposureChannels()}, "connector.get_issue").Exposure
	if err := valid.Validate(); err != nil || valid.IsZero() || !valid.Equal(valid) || valid.Equal(ExposureRules{}) || !(ExposureRules{}).Equal(ExposureRules{Reads: []ActionClass{}}) {
		t.Fatalf("valid rules: %v", err)
	}
	for name, rules := range map[string]ExposureRules{
		"mode":             exposurePolicy(ExposureRule{OnObserved: "always"}).Exposure,
		"channel":          exposurePolicy(ExposureRule{UnknownChannels: []ExposureChannel{"wifi"}}).Exposure,
		"before recording": exposurePolicy(ExposureRule{UnknownChannels: []ExposureChannel{ChannelBeforeRecording}}).Exposure,
		"repeated channel": exposurePolicy(ExposureRule{UnknownChannels: []ExposureChannel{ChannelBrief, ChannelBrief}}).Exposure,
		"empty channels":   exposurePolicy(ExposureRule{UnknownChannels: []ExposureChannel{}}).Exposure,
		"action":           {Actions: map[ActionClass]ExposureRule{"Not An Action": {}}},
		"read":             {Reads: []ActionClass{"Not An Action"}},
		"repeated read":    {Reads: []ActionClass{exposedAction, exposedAction}},
	} {
		if err := rules.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate() = %v, want ErrInvalid", name, err)
		}
	}
	if slices.Contains(ExposureChannels(), ChannelBeforeRecording) {
		t.Error("before_recording can be listed in a filter")
	}
}
