package workflows

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeploymentExamplesCompile(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "deployments", "examples", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 4 {
		t.Fatalf("expected at least 4 deployment examples, got %v", files)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Compile(string(raw), Compiler{})
		if err != nil || !res.Valid || res.Plan == nil {
			t.Fatalf("%s: compile err=%v diagnostics=%+v", f, err, res.Diagnostics)
		}
		if len(res.Plan.Jobs) == 0 {
			t.Fatalf("%s: compiled plan has no jobs", f)
		}
	}
}
