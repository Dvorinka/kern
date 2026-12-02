package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func TestUploadSourceRejectsOverLimitAndDeletesBlob(t *testing.T) {
	dsn := os.Getenv("KERN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KERN_TEST_DATABASE_URL not set")
	}
	if !strings.Contains(dsn, "kern_test") {
		t.Skip("refusing to run against a non-kern_test database")
	}
	ctx := context.Background()
	lockTestDB(t, ctx, dsn)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	user, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	p, err := st.CreateProject(ctx, user.OrgID, "source-"+uuid.NewString()[:8], "Source", "", "source/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	blobStore, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	s := &Server{
		Cfg:   &config.Config{SourceMaxBytes: 10},
		Store: st,
		Blobs: blobStore,
		Log:   zap.NewNop(),
	}

	gin.SetMode(gin.TestMode)
	digest := strings.Repeat("a", 64)
	upload := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPut, "/?sha256="+digest, strings.NewReader(body))
		c.Request.ContentLength = -1 // chunked clients must be capped by bytes read, not headers
		c.Set(ctxUser, user)
		c.Params = gin.Params{{Key: "project", Value: p.Slug}}
		s.uploadSource(c)
		return w
	}

	if w := upload("01234567890"); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d body=%s", w.Code, w.Body.String())
	}
	ref := bundleRef(p.Slug, digest)
	if rc, _, err := blobStore.Open(ref); err != nil || rc != nil {
		t.Fatalf("oversized blob retained rc=%v err=%v", rc != nil, err)
	}
	if w := upload("0123456789"); w.Code != http.StatusCreated {
		t.Fatalf("exact-limit status = %d body=%s", w.Code, w.Body.String())
	}
	if rc, size, err := blobStore.Open(ref); err != nil || rc == nil || size != 10 {
		t.Fatalf("exact-limit blob missing rc=%v size=%d err=%v", rc != nil, size, err)
	} else {
		rc.Close()
	}
}
