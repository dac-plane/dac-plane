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
	if len(names) != 22 || names[19] != "00020_task_and_provider_lists.sql" || names[20] != "00021_task_messages.sql" || names[21] != "00022_rollout_probe.sql" {
		t.Fatalf("operations migrations = %v, want released migrations plus probe 22", names)
	}
	if !slices.IsSorted(names) {
		t.Fatalf("operations migrations are not sorted: %v", names)
	}
	if CurrentVersion != 22 || MinServeVersion != 13 {
		t.Fatalf("operations range = %d..%d, want 13..22", MinServeVersion, CurrentVersion)
	}
	for _, version := range []int64{13, 14, 15, 16, 17, 18, 19, 20, 21} {
		if err := CheckServable(version); err != nil {
			t.Errorf("CheckServable(%d) = %v", version, err)
		}
	}
	for _, version := range []int64{12, 23} {
		if err := CheckServable(version); err == nil {
			t.Errorf("CheckServable(%d) succeeded", version)
		}
	}
}
