package workflows

import (
	"strings"
	"testing"
)

func TestGitHubAttestationActionWarnsWithKernAlternative(t *testing.T) {
	src := `
name: release
on: push
jobs:
  release:
    runs-on: ubuntu-latest
    permissions:
      contents: write
      id-token: write
    steps:
      - uses: actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8
        with:
          subject-path: dist/*
`
	res, err := Compile(src, Compiler{DefaultImage: "ubuntu:24.04"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid {
		t.Fatalf("expected valid compile (warning only), diagnostics=%+v", res.Diagnostics)
	}
	found := false
	for _, d := range res.Diagnostics {
		if d.Code == "github-attestation" && d.Level == "warning" {
			if !strings.Contains(d.Message, "kern attest create") || !strings.Contains(d.Message, "docs/job-oidc.md") {
				t.Fatalf("diagnostic message lacks KERN alternative: %s", d.Message)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("missing github-attestation warning, diagnostics=%+v", res.Diagnostics)
	}
}
