package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
)

func TestCachedOrgSettingsInvalidatesOnWrite(t *testing.T) {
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
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	t.Cleanup(func() {
		_ = st.PutOrgSetting(context.Background(), owner.OrgID, "disk_alert_pct", "")
	})
	s := &Server{Store: st, Log: zap.NewNop()}
	raw, err := s.cachedOrgSettings(ctx, owner.OrgID)
	if err != nil {
		t.Fatalf("cached org settings: %v", err)
	}
	// A direct store update bypasses the API invalidation hook; the cached
	// snapshot must still be served inside the 15s TTL.
	if err := st.PutOrgSetting(ctx, owner.OrgID, "disk_alert_pct", "42"); err != nil {
		t.Fatalf("direct setting write: %v", err)
	}
	cached, err := s.cachedOrgSettings(ctx, owner.OrgID)
	if err != nil {
		t.Fatalf("cached org settings second read: %v", err)
	}
	if string(cached) != string(raw) {
		t.Fatalf("cache missed before TTL: got %s want %s", cached, raw)
	}
	if got := settingsValue(cached, "disk_alert_pct", ""); got == "42" {
		t.Fatal("cache unexpectedly returned the direct store write")
	}

	// PUT /settings invalidates the cache so the next heartbeat reads the write.
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/settings",
		strings.NewReader(`{"disk_alert_pct":"17"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(ctxUser, owner)
	s.putOrgSettings(c)
	if w.Code != http.StatusOK {
		t.Fatalf("putOrgSettings status = %d body=%s", w.Code, w.Body.String())
	}
	fresh, err := s.cachedOrgSettings(ctx, owner.OrgID)
	if err != nil {
		t.Fatalf("cached org settings after write: %v", err)
	}
	if got := settingsValue(fresh, "disk_alert_pct", ""); got != "17" {
		var decoded map[string]any
		_ = json.Unmarshal(fresh, &decoded)
		t.Fatalf("disk_alert_pct after PUT = %q (raw %s), want 17", got, fresh)
	}
}
