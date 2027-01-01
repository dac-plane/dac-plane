//go:build operationstest

package migrations

import (
	"io/fs"
	"slices"
	"testing"
)

func TestOperationsSourceAddsOnlyTheRolloutProbe(t *testing.T) {
	entries, err := fs.ReadDir(Source, ".")
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	if len(names) != 29 || names[20] != "00021_task_messages.sql" || names[21] != "00022_agent_suspension.sql" || names[22] != "00023_environment_observation_failed.sql" || names[23] != "00024_attention_action_proposal.sql" || names[24] != "00025_authority_seals.sql" || names[25] != "00026_attempt_exposure.sql" || names[26] != "00027_exposure_rules.sql" || names[27] != "00028_closed_channels.sql" || names[28] != "00029_rollout_probe.sql" {
		t.Fatalf("operations migrations = %v, want released migrations plus probe 29", names)
	}
	if !slices.IsSorted(names) {
		t.Fatalf("operations migrations are not sorted: %v", names)
	}
	if CurrentVersion != 29 || MinServeVersion != 13 {
		t.Fatalf("operations range = %d..%d, want 13..29", MinServeVersion, CurrentVersion)
	}
	for _, version := range []int64{13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29} {
		if err := CheckServable(version); err != nil {
			t.Errorf("CheckServable(%d) = %v", version, err)
		}
	}
	for _, version := range []int64{12, 30} {
		if err := CheckServable(version); err == nil {
			t.Errorf("CheckServable(%d) succeeded", version)
		}
	}
}
