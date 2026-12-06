package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestIsClientCanceledHeartbeat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/heartbeat", nil).WithContext(ctx)

	if !isClientCanceled(c, context.Canceled) {
		t.Fatal("expected isClientCanceled=true when request context and store error are both canceled")
	}

	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/heartbeat", nil)
	if isClientCanceled(c2, context.Canceled) {
		t.Fatal("expected isClientCanceled=false when request context is still active")
	}
}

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
