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

func TestParseTestOutput(t *testing.T) {
	raw := strings.Join([]string{
		"\x1b[32m--- PASS: TestAlpha (0.25s)\x1b[0m",
		"--- FAIL: TestBeta (1.50s)",
		"--- SKIP: TestGamma (0.00s)",
		"ok  \texample.com/pkg/a\t0.420s",
		"FAIL\texample.com/pkg/b\t1.100s",
		"?   \texample.com/pkg/empty\t0.000s",
		"\x1b[32m✓\x1b[0m src/foo.test.ts (3 tests) 145ms",
		"× src/bar.test.ts (2 tests, 1 failed) 2.5s",
		"PASS src/baz.spec.ts (320 ms)",
		"FAIL src/qux.spec.ts (1.2 s)",
		"  [1/2] [chromium] › tests/login.spec.ts:12:5 › signs in (450ms)",
		"test crate::mod::it_works ... ok",
		"test crate::mod::it_fails ... FAILED",
		"test crate::mod::it_ignored ... ignored",
		"tests/test_api.py::test_ok PASSED",
		"tests/test_api.py::test_bad FAILED",
		"tests/test_api.py::test_skip SKIPPED",
	}, "\n")

	got := ParseTestOutput([]byte(raw))
	byName := make(map[string]TestResult, len(got))
	for _, r := range got {
		byName[r.Name] = r
	}
	checks := []struct {
		name   string
		status string
		durMS  int64
	}{
		{"TestAlpha", "pass", 250},
		{"TestBeta", "fail", 1500},
		{"TestGamma", "skip", 0},
		{"example.com/pkg/a", "pass", 420},
		{"example.com/pkg/b", "fail", 1100},
		{"src/foo.test.ts", "pass", 145},
		{"src/bar.test.ts", "fail", 2500},
		{"src/baz.spec.ts", "pass", 320},
		{"src/qux.spec.ts", "fail", 1200},
		{"tests/login.spec.ts:12:5 › signs in", "pass", 450},
		{"crate::mod::it_works", "pass", 0},
		{"crate::mod::it_fails", "fail", 0},
		{"crate::mod::it_ignored", "skip", 0},
		{"tests/test_api.py::test_ok", "pass", 0},
		{"tests/test_api.py::test_bad", "fail", 0},
		{"tests/test_api.py::test_skip", "skip", 0},
	}
	if len(got) != len(checks) {
		t.Fatalf("parsed %d results, want %d: %+v", len(got), len(checks), got)
	}
	for _, c := range checks {
		r, ok := byName[c.name]
		if !ok {
			t.Errorf("missing %q in %+v", c.name, got)
			continue
		}
		if r.Status != c.status || r.DurationMS != c.durMS {
			t.Errorf("%q = (%s, %dms), want (%s, %dms)", c.name, r.Status, r.DurationMS, c.status, c.durMS)
		}
	}
	if _, ok := byName["example.com/pkg/empty"]; ok {
		t.Fatalf("no-test package line must be ignored")
	}

	// Primary structured report wins on duplicate names.
	merged := mergeTestResults(
		[]TestResult{{Name: "TestAlpha", Status: "fail", DurationMS: 999}},
		[]TestResult{
			{Name: "TestAlpha", Status: "pass", DurationMS: 250},
			{Name: "TestBeta", Status: "pass", DurationMS: 100},
		},
	)
	if len(merged) != 2 || merged[0].Status != "fail" || merged[0].DurationMS != 999 || merged[1].Name != "TestBeta" {
		t.Fatalf("mergeTestResults = %+v", merged)
	}
}
