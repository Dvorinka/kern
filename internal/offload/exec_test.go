package offload

import (
	"os/exec"
	"strings"
	"testing"
)

func TestDefaultServePortIsHighTCPPort(t *testing.T) {
	for range 32 {
		port := DefaultServePort()
		if port < 20000 || port >= 60000 {
			t.Fatalf("port = %d", port)
		}
	}
}

func TestGeneratedExecWorkflowCachesDependencies(t *testing.T) {
	yaml := GeneratedExecWorkflow("./gradlew assembleDebug", []string{"linux"}, nil, "", 0)
	for _, want := range []string{
		"- name: Restore Gradle cache",
		"if: ${{ hashFiles('**/*.gradle', '**/*.gradle.kts', '**/gradle-wrapper.properties', '**/libs.versions.toml', '!.kern-cache/**', '!**/node_modules/**') != '' }}",
		"            .kern-cache/gradle/caches\n",
		"restore-keys: kern-exec-gradle-",
		"- name: Restore npm cache",
		"- name: Restore pnpm cache",
		`export GRADLE_USER_HOME="$PWD/.kern-cache/gradle"`,
	} {
		if !strings.Contains(yaml, want) {
			t.Fatalf("missing %q in:\n%s", want, yaml)
		}
	}
	// Caches restore before the command runs.
	if strings.Index(yaml, "Restore Gradle cache") > strings.Index(yaml, "- name: Run command") {
		t.Fatal("cache step must precede the command")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(execCacheEnv + "./gradlew assembleDebug\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cache env shell invalid: %v\n%s", err, out)
	}
}

func TestExecCacheEnvPnpmOnlyWhenLockfile(t *testing.T) {
	run := func(dir string) string {
		cmd := exec.Command("sh", "-c", execCacheEnv+`printf %s "${npm_config_store_dir:-}"`)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	dir := t.TempDir()
	if got := run(dir); got != "" {
		t.Fatalf("store dir exported without pnpm lockfile: %q", got)
	}
	cmd := exec.Command("sh", "-c", "mkdir -p web && touch web/pnpm-lock.yaml")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if got := run(dir); !strings.HasSuffix(got, "/.kern-cache/pnpm-store") {
		t.Fatalf("store dir = %q", got)
	}
}
