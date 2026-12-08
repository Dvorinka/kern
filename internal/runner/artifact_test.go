package runner

import "testing"

func TestSelectArtifactNames(t *testing.T) {
	all := []string{"bins-linux-amd64", "bins-linux-arm64", "sbom"}
	got := selectArtifactNames(all, "bins-*")
	if len(got) != 2 || got[0] != all[0] || got[1] != all[1] {
		t.Fatalf("selectArtifactNames bins-* = %v", got)
	}
	if got := selectArtifactNames(all, ""); len(got) != len(all) {
		t.Fatalf("empty pattern = %v", got)
	}
	if got := selectArtifactNames(all, "missing-*"); len(got) != 0 {
		t.Fatalf("missing pattern = %v", got)
	}
}

func TestWithBool(t *testing.T) {
	if !withBool(StepSpec{With: map[string]any{"merge-multiple": true}}, "merge-multiple", false) {
		t.Error("bool true not decoded")
	}
	if !withBool(StepSpec{With: map[string]any{"merge-multiple": "true"}}, "merge-multiple", false) {
		t.Error("string true not decoded")
	}
	if withBool(StepSpec{}, "merge-multiple", false) {
		t.Error("missing key should use false default")
	}
}
