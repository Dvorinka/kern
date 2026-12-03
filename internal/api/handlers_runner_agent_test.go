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

func TestLabelsCoverReleaseSelfHostedShape(t *testing.T) {
	have := []string{"kern", "self-hosted", "linux", "linux-amd64", "x64", "ubuntu-latest", "docker"}
	if !labelsCover(have, []string{"self-hosted", "linux", "x64"}) {
		t.Fatal("fleet linux/x64 labels must cover legacy GitHub self-hosted release shape")
	}
	if labelsCover(have, []string{"self-hosted", "windows", "x64"}) {
		t.Fatal("linux runner must not cover windows release jobs")
	}
}
