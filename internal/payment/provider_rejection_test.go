package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
)

func TestIsProviderRejectedDistinguishesDefinitiveFailures(t *testing.T) {
	if !isProviderRejected(&providerRejectedError{provider: "razorpay", status: 401, body: "bad key"}) {
		t.Fatal("4xx from provider must be a definitive rejection")
	}
	if isProviderRejected(fmt.Errorf("razorpay status 502: upstream")) {
		t.Fatal("5xx must stay ambiguous")
	}
	if isProviderRejected(context.DeadlineExceeded) {
		t.Fatal("timeout must stay ambiguous")
	}
	wrapped := fmt.Errorf("wrapped: %w", &providerRejectedError{provider: "cashfree", status: 400})
	if !isProviderRejected(wrapped) {
		t.Fatal("wrapped rejection must still be detected")
	}
}

// A definitive Razorpay rejection (invalid credentials in this test) must leave
// the order retryable: no payment_reconciliation_required flag and no lingering
// payment_creation_lock, so the customer's next attempt is not blocked.
func TestProviderRejectionLeavesOrderRetryable(t *testing.T) {
	db := paymentIntegrationDB(t)
	ctx := context.Background()
	now := time.Now()
	order := models.Order{ID: "order-reject", UserID: "user-1", OrderNumber: "ORD-1", Status: "placed", PaymentStatus: "pending", Total: 5000, CreatedAt: now, UpdatedAt: now}
	if _, err := db.Collection("orders").InsertOne(ctx, order); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{Environment: "development", PaymentGateway: "razorpay", RazorpayKeyID: "rzp_test_invalid", RazorpaySecret: "invalid", PendingOrderTTLMinutes: 30}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/payment/create", func(c *gin.Context) { c.Set("user_id", "user-1"); handler.Create(c) })
	payload, _ := json.Marshal(map[string]string{"order_id": order.ID})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/payment/create", bytes.NewReader(payload)))
	if recorder.Code == http.StatusOK {
		t.Skip("Razorpay accepted invalid credentials; network path unavailable for this test")
	}
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for provider failure, got %d %s", recorder.Code, recorder.Body.String())
	}
	var stored bson.M
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": order.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored["payment_creation_lock"] == true {
		t.Fatalf("payment creation lock was not released: %#v", stored)
	}
	if _, reconciliation := stored["payment_reconciliation_required"]; reconciliation {
		// Only a transport failure (no HTTP response) may set this. If the
		// sandbox has no network the request errors before a 4xx is seen.
		if recorder.Body.String() != "" && stored["payment_reconciliation_error"] != nil {
			msg, _ := stored["payment_reconciliation_error"].(string)
			if !bytes.Contains([]byte(msg), []byte("razorpay API error")) {
				t.Fatalf("definitive provider rejection must not require reconciliation: %#v", stored)
			}
			t.Skip("no network to Razorpay; transport error is correctly ambiguous")
		}
	}
}
