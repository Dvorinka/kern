package api

import (
	"slices"
	"testing"
)

func TestMissingConfigRefsSkipsBuiltinGitHubToken(t *testing.T) {
	got := missingConfigRefs(`
env:
  TOKEN: ${{ secrets.GITHUB_TOKEN }}
  MISSING_SECRET: ${{ secrets.MISSING_SECRET }}
  MISSING_VAR: ${{ vars.MISSING_VAR }}
`, map[string]bool{}, map[string]bool{}, true)
	want := []string{"secrets.MISSING_SECRET", "vars.MISSING_VAR"}
	if !slices.Equal(got, want) {
		t.Fatalf("missing refs = %v, want %v", got, want)
	}
}
