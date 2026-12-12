package offload

import (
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

// Runners provide persistent dependency caches and the fleet Gradle mirror via
// GRADLE_USER_HOME/npm_config_cache. v0.25.0 overrode them with workspace
// paths, silently bypassing both; the generated workflow must leave them alone.
func TestGeneratedExecWorkflowKeepsRunnerCaches(t *testing.T) {
	yaml := GeneratedExecWorkflow("./gradlew assembleDebug", []string{"linux"}, []string{"out"}, "dist", 4173, 0, 0)
	for _, banned := range []string{"GRADLE_USER_HOME", "npm_config_cache", "store_dir", "actions/cache"} {
		if strings.Contains(yaml, banned) {
			t.Fatalf("generated workflow touches runner cache setting %q:\n%s", banned, yaml)
		}
	}
}
