package api

import (
	"context"
	"crypto/sha256"
	"fmt"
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

func TestValidSourceBundleRefRejectsTraversal(t *testing.T) {
	blobStore, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Blobs: blobStore, Log: zap.NewNop()}
	p := store.Project{OrgID: uuid.New(), Slug: "proj"}
	if _, _, err := blobStore.Put("artifacts/orgb/secret.tar.gz", strings.NewReader("secret")); err != nil {
		t.Fatal(err)
	}
	bad := "sources/" + p.OrgID.String() + "/" + p.Slug + "/../../../artifacts/orgb/secret.tar.gz"
	if s.validSourceBundleRef(context.Background(), p, bad) {
		t.Fatalf("validSourceBundleRef accepted traversal key %q", bad)
	}
	good := bundleRef(p.OrgID, p.Slug, "")
	if _, _, err := blobStore.Put(good, strings.NewReader("bundle")); err != nil {
		t.Fatal(err)
	}
	if !s.validSourceBundleRef(context.Background(), p, good) {
		t.Fatalf("validSourceBundleRef rejected valid bundle %q", good)
	}
}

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
	digestOf := func(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }
	var digest string
	upload := func(body string) *httptest.ResponseRecorder {
		digest = digestOf(body)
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
	ref := bundleRef(p.OrgID, p.Slug, digest)
	if !strings.HasPrefix(ref, "sources/"+user.OrgID.String()+"/"+p.Slug+"/") {
		t.Fatalf("bundle ref is not org-scoped: %s", ref)
	}
	if rc, _, err := blobStore.Open(ref); err != nil || rc != nil {
		t.Fatalf("oversized blob retained rc=%v err=%v", rc != nil, err)
	}
	if w := upload("0123456789"); w.Code != http.StatusCreated {
		t.Fatalf("exact-limit status = %d body=%s", w.Code, w.Body.String())
	}
	ref = bundleRef(p.OrgID, p.Slug, digest)
	if rc, size, err := blobStore.Open(ref); err != nil || rc == nil || size != 10 {
		t.Fatalf("exact-limit blob missing rc=%v size=%d err=%v", rc != nil, size, err)
	} else {
		rc.Close()
	}

	badDigest := digestOf("different content")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/?sha256="+badDigest, strings.NewReader("0123456789"))
	c.Set(ctxUser, user)
	c.Params = gin.Params{{Key: "project", Value: p.Slug}}
	s.uploadSource(c)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "digest_mismatch") {
		t.Fatalf("digest mismatch status = %d body=%s", w.Code, w.Body.String())
	}
	if rc, _, err := blobStore.Open(bundleRef(p.OrgID, p.Slug, badDigest)); err != nil || rc != nil {
		t.Fatalf("mismatched blob retained rc=%v err=%v", rc != nil, err)
	}
}
