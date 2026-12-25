package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseJUnitXMLFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	results, format, err := ParseTestReport(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if format != "junit" || len(results) != 3 {
		t.Fatalf("format=%q results=%+v", format, results)
	}
	if results[0].Name != "pkg/a::TestPass" || results[0].Status != "pass" || results[0].DurationMS != 125 {
		t.Fatalf("pass case = %+v", results[0])
	}
	if results[1].Status != "fail" || !strings.Contains(results[1].Message, "expected 1, got 2") {
		t.Fatalf("fail case = %+v", results[1])
	}
	if results[2].Status != "skip" {
		t.Fatalf("skip case = %+v", results[2])
	}
}

func TestParseGoTestJSONFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "gotest.json"))
	if err != nil {
		t.Fatal(err)
	}
	results, format, err := ParseTestReport(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if format != "gotest" || len(results) != 3 {
		t.Fatalf("format=%q results=%+v", format, results)
	}
	if results[0].Name != "example/pkg::TestOK" || results[0].Status != "pass" || results[0].DurationMS != 500 {
		t.Fatalf("ok case = %+v", results[0])
	}
	if results[1].Status != "fail" || results[1].DurationMS != 250 || !strings.Contains(results[1].Message, "boom") {
		t.Fatalf("bad case = %+v", results[1])
	}
	if results[2].Status != "skip" {
		t.Fatalf("skip case = %+v", results[2])
	}
}

func TestParsePlaywrightJSONFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "playwright.json"))
	if err != nil {
		t.Fatal(err)
	}
	results, format, err := ParseTestReport(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if format != "playwright" || len(results) != 2 {
		t.Fatalf("format=%q results=%+v", format, results)
	}
	if results[0].Name != "e2e/app.spec.ts::logs in" || results[0].Status != "pass" || results[0].DurationMS != 1200 {
		t.Fatalf("pass case = %+v", results[0])
	}
	if results[1].Status != "fail" || results[1].DurationMS != 800 || !strings.Contains(results[1].Message, "Timed out") {
		t.Fatalf("fail case = %+v", results[1])
	}
}

func TestCollectTestResultsScansWorkspace(t *testing.T) {
	ws := t.TempDir()
	junit, err := os.ReadFile(filepath.Join("testdata", "junit.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "test-results"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "test-results", "junit.xml"), junit, 0o644); err != nil {
		t.Fatal(err)
	}
	// Unrelated JSON files must be ignored without failing the scan.
	if err := os.WriteFile(filepath.Join(ws, "package.json"), []byte(`{"name":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	results := CollectTestResults(ws)
	if len(results) != 3 {
		t.Fatalf("collected %d results, want 3: %+v", len(results), results)
	}
}

func TestJobEnvQuarantinedTestsGating(t *testing.T) {
	makeExec := func(trust string, on bool, names []string) *executor {
		claim := &Claim{}
		claim.Job.ID = "job-1"
		claim.Job.FlakyQuarantine = on
		claim.Job.QuarantinedTests = names
		claim.Run.TrustLevel = trust
		return &executor{
			cfg:   Config{WorkRoot: t.TempDir(), Name: "test"},
			c:     &client{base: "https://ci.example.com/"},
			jobID: "job-1",
			claim: claim,
		}
	}
	got := makeExec("trusted", true, []string{"pkg/a::TestFlaky", "pkg/b::TestOther"}).jobEnv()
	if got["KERN_QUARANTINED_TESTS"] != "pkg/a::TestFlaky,pkg/b::TestOther" {
		t.Fatalf("KERN_QUARANTINED_TESTS = %q", got["KERN_QUARANTINED_TESTS"])
	}
	for _, trust := range []string{"trusted", "protected", "deployment"} {
		env := makeExec(trust, true, []string{"x"}).jobEnv()
		if env["KERN_QUARANTINED_TESTS"] != "x" {
			t.Fatalf("%s quarantine env = %q", trust, env["KERN_QUARANTINED_TESTS"])
		}
	}
	for _, trust := range []string{"fork", "pull_request"} {
		env := makeExec(trust, true, []string{"x"}).jobEnv()
		if _, ok := env["KERN_QUARANTINED_TESTS"]; ok {
			t.Fatalf("%s must not receive quarantine env", trust)
		}
	}
	if _, ok := makeExec("trusted", false, []string{"x"}).jobEnv()["KERN_QUARANTINED_TESTS"]; ok {
		t.Fatal("opt-out project must not receive quarantine env")
	}
}
