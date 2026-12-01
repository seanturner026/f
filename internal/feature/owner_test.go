package feature

import "testing"

func TestBranchOwner(t *testing.T) {
	owns := branchOwner([]string{"cr-migration", "cr-migration-foundry", "other"}, "cr-migration")
	for branch, want := range map[string]bool{
		"cr-migration":               true,
		"cr-migration-tests":         true,
		"cr-migration-foundry":       false, // the longer feature's branch
		"cr-migration-foundry-tests": false,
		"cr-migrationx":              false,
		"other":                      false,
	} {
		if got := owns(branch); got != want {
			t.Errorf("owns(%q) = %v, want %v", branch, got, want)
		}
	}
}
