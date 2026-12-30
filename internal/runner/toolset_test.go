package runner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestIsSystemBinDir(t *testing.T) {
	cases := map[string]bool{
		`C:\Windows\System32`:                      true,
		`C:\Program Files\Git\cmd`:                 true,
		`C:\Program Files (x86)\Common Files\x`:    true,
		`C:\ProgramData\chocolatey\bin`:            true,
		`D:\Windows`:                               true,
		`c:\users\pc\.cargo\bin`:                   false,
		`C:\Users\PC\AppData\Local\Programs\Devin`: false,
		`C:\tools`:       false,
		`/usr/local/bin`: false,
		`bin`:            false,
	}
	for in, want := range cases {
		if got := isSystemBinDir(in); got != want {
			t.Errorf("isSystemBinDir(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestIsWritableDir(t *testing.T) {
	dir := t.TempDir()
	if !isWritableDir(dir) {
		t.Fatal("temp dir should be writable")
	}
	if isWritableDir(filepath.Join(dir, "missing")) {
		t.Fatal("missing dir reported writable")
	}
	f := filepath.Join(dir, "afile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if isWritableDir(f) {
		t.Fatal("regular file reported as writable dir")
	}
}

func TestPickToolBin(t *testing.T) {
	writable := t.TempDir()
	other := t.TempDir()
	missing := filepath.Join(t.TempDir(), "nope")

	cases := []struct {
		name string
		path string
		want string
	}{
		{"writable absolute picked", writable, writable},
		{"first writable in PATH order", writable + string(os.PathListSeparator) + other, writable},
		{"relative entries skipped", "bin" + string(os.PathListSeparator) + "." + string(os.PathListSeparator) + writable, writable},
		{"nonexistent absolute skipped", missing + string(os.PathListSeparator) + writable, writable},
		{"nothing usable", "bin" + string(os.PathListSeparator) + missing, ""},
		{"empty PATH", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pickToolBin(tc.path); got != tc.want {
				t.Fatalf("pickToolBin(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestToolsetHealDue(t *testing.T) {
	a := &Agent{}
	missing := []string{"minisign"}

	if !a.toolsetHealDue(missing) {
		t.Fatal("first attempt for a set should be due")
	}
	if a.toolsetHealDue(missing) {
		t.Fatal("identical set inside cooldown should not be due")
	}
	if !a.toolsetHealDue([]string{"gh", "minisign"}) {
		t.Fatal("changed missing set should heal immediately")
	}
	a.toolsetHealAt = time.Now().Add(-toolsetHealCooldown - time.Second)
	if !a.toolsetHealDue([]string{"gh", "minisign"}) {
		t.Fatal("identical set past cooldown should be due again")
	}
}

// A healed (empty) sweep must serialize as [] — JSON null decodes to a
// nil pointer server-side, which means "no report" and leaves stale
// drift recorded forever.
func TestMissingToolsReportEmptySerializesAsArray(t *testing.T) {
	a := &Agent{toolsetValid: true}
	b, err := json.Marshal(a.missingToolsReport())
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "[]" {
		t.Fatalf("empty report marshals to %s, want []", b)
	}
}

// Darwin plans must exist — macOS host executors otherwise report
// permanent unhealable drift for every curated tool.
func TestDarwinPlansExist(t *testing.T) {
	for name, plan := range map[string]string{
		"gh": ghInstall, "minisign": minisignInstall,
		"trivy": trivyInstall, "osv-scanner": osvScannerInstall, "gitleaks": gitleaksInstall,
	} {
		if !strings.Contains(plan, "Darwin)") {
			t.Fatalf("%s: no Darwin branch in install plan", name)
		}
	}
}

// Windows plans must cover both arches — a regression that drops the
// arm64 branch leaves Windows-on-ARM runners unable to self-heal.
// trivy is exempt: upstream ships no Windows ARM64 asset.
func TestWindowsPlansCoverARM(t *testing.T) {
	for name, plan := range map[string]string{
		"gh": ghInstall, "minisign": minisignInstall,
		"osv-scanner": osvScannerInstall, "gitleaks": gitleaksInstall,
	} {
		idx := strings.Index(plan, "MINGW*|MSYS*|CYGWIN*|Windows*)")
		if idx < 0 {
			t.Fatalf("%s: no Windows branch in install plan", name)
		}
		win := plan[idx:]
		if !strings.Contains(win, "arm64") && !strings.Contains(win, "aarch64") {
			t.Fatalf("%s: Windows branch has no ARM arch case", name)
		}
		if !strings.Contains(win, "KERN_TOOL_BIN") {
			t.Fatalf("%s: Windows branch does not install into KERN_TOOL_BIN", name)
		}
	}
	if idx := strings.Index(trivyInstall, "MINGW*|MSYS*|CYGWIN*|Windows*)"); idx < 0 {
		t.Fatal("trivy: no Windows branch in install plan")
	}
}

// Install plans are shell strings assembled by concatenation — a
// malformed quote or case terminator only surfaces when a runner tries
// to heal. Parse every plan without executing it.
func TestInstallPlansParseAsShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh available")
	}
	for name, plan := range toolInstalls {
		for _, fix := range plan.Fix {
			if out, err := exec.Command(sh, "-n", "-c", fix).CombinedOutput(); err != nil {
				t.Errorf("%s: install plan does not parse: %v: %s", name, err, strings.TrimSpace(string(out)))
			}
		}
	}
}

func TestLinuxToolFailureCleansTemp(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("requires sh")
	}
	root := t.TempDir()
	cmd := exec.Command(sh, "-c", "true"+linuxToolTemp+` && touch "$tmp/archive" && exit 42`)
	cmd.Env = append(os.Environ(), "TMPDIR="+root, "KERN_TOOL_BIN="+root)
	if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 42 {
		t.Fatalf("plan failed before simulated install error: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("leftovers: %v, %v", entries, err)
	}
}

func TestLinuxHostToolRejectsInvisibleDestination(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux install destination")
	}
	for _, dir := range []string{"relative", t.TempDir()} {
		t.Setenv("KERN_TOOL_BIN", dir)
		if err := installHostTool(t.Context(), "gh"); err == nil || !strings.Contains(err.Error(), "on PATH") {
			t.Fatalf("destination %q: %v", dir, err)
		}
	}
}
