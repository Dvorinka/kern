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
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
)

func TestGetWebhookDeliveryRendersTrimmedPayload(t *testing.T) {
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
	deliveryID := "trim-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(context.Background(), `DELETE FROM webhook_deliveries WHERE delivery_id = $1`, deliveryID)
	})
	fresh, err := st.SaveWebhookDelivery(ctx, "github", deliveryID, "check_suite",
		[]byte(`{"action":"completed","repository":{"full_name":"acme/repo"},"check_suite":{"id":42}}`), &owner.OrgID)
	if err != nil || !fresh {
		t.Fatalf("save delivery fresh=%v err=%v", fresh, err)
	}
	if err := st.MarkWebhookProcessed(ctx, deliveryID, "ignored", "no workflows subscribed to check_suite"); err != nil {
		t.Fatalf("mark processed: %v", err)
	}
	rows, err := st.WebhookDeliveries(ctx, owner.OrgID, "ignored", "check_suite", 20)
	if err != nil {
		t.Fatalf("list deliveries: %v", err)
	}
	var id uuid.UUID
	for _, row := range rows {
		if row.DeliveryID == deliveryID {
			id = row.ID
			break
		}
	}
	if id == uuid.Nil {
		t.Fatalf("saved delivery %s not listed", deliveryID)
	}

	gin.SetMode(gin.TestMode)
	s := &Server{Store: st, Log: zap.NewNop()}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/webhooks/deliveries/"+id.String(), nil).WithContext(ctx)
	c.Params = gin.Params{{Key: "id", Value: id.String()}}
	c.Set(ctxUser, owner)
	s.getWebhookDelivery(c)
	if w.Code != http.StatusOK {
		t.Fatalf("getWebhookDelivery status = %d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		Delivery store.WebhookDelivery `json:"delivery"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	var stub map[string]any
	if err := json.Unmarshal(out.Delivery.Payload, &stub); err != nil {
		t.Fatalf("decode trimmed payload: %v", err)
	}
	if stub["trimmed"] != true || stub["event"] != "check_suite" || stub["repo"] != "acme/repo" {
		t.Fatalf("trimmed payload = %v", stub)
	}
	if out.Delivery.Status != "ignored" || out.Delivery.Error == "" || out.Delivery.ReceivedAt.IsZero() {
		t.Fatalf("delivery metadata missing: %+v", out.Delivery)
	}
}
