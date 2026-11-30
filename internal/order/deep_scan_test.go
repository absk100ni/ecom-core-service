package order

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestStockIncrementBumpsProductVersion(t *testing.T) {
	plain := stockIncrement(models.OrderItem{ProductID: "p"}, 2)
	if plain["version"] != 1 || plain["stock"] != 2 {
		t.Fatalf("stock increment must bump version: %#v", plain)
	}
	variant := stockIncrement(models.OrderItem{ProductID: "p", VariantID: "v"}, -1)
	if variant["version"] != 1 || variant["variants.$[variant].stock"] != -1 {
		t.Fatalf("variant stock increment must bump version: %#v", variant)
	}
}

func TestTransactionUnavailableIgnoresReplicaSetOutage(t *testing.T) {
	if transactionUnavailable(context.DeadlineExceeded) {
		t.Fatal("timeout must not be treated as standalone topology")
	}
	if transactionUnavailable(errReplicaSetNoPrimary) {
		t.Fatal("replica set outage must surface as reconciliation, not compensating fallback")
	}
	if !transactionUnavailable(errStandalone) {
		t.Fatal("standalone server error must enable the compensating path")
	}
}

type stringErr string

func (e stringErr) Error() string { return string(e) }

var (
	errReplicaSetNoPrimary = stringErr("server selection error: replica set has no primary")
	errStandalone          = stringErr("(IllegalOperation) Transaction numbers are only allowed on a replica set member or mongos")
)

func ensureIdempotencyIndex(t *testing.T, db *mongo.Database) {
	t.Helper()
	_, err := db.Collection("orders").Indexes().CreateOne(context.Background(), mongo.IndexModel{
		Keys:    bson.D{{Key: "idempotency_owner", Value: 1}, {Key: "idempotency_key", Value: 1}},
		Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"idempotency_owner": bson.M{"$type": "string", "$gt": ""}, "idempotency_key": bson.M{"$type": "string", "$gt": ""}}),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyReplayDoesNotReturnDeadOrder(t *testing.T) {
	db := concurrencyDB(t)
	ensureIdempotencyIndex(t, db)
	ctx := context.Background()
	product := models.Product{ID: "replay-product", Name: "Switch", Category: "test", Price: 5000, Stock: 5, SKU: "SW-2", IsActive: true, Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("products").InsertOne(ctx, product); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{PartialPaymentEnabled: false}}
	item := models.CartItem{ProductID: product.ID, Name: product.Name, Price: product.Price, Quantity: 1}
	key := "replay-key-1234567890"
	first, _, err := handler.PlaceOrder(ctx, "user-a", []models.CartItem{item}, models.Address{Phone: "9999999999"}, "", "", "full", false, key)
	if err != nil {
		t.Fatal(err)
	}
	// Still live: the replay must return the same order and not touch stock.
	replay, _, err := handler.PlaceOrder(ctx, "user-a", []models.CartItem{item}, models.Address{Phone: "9999999999"}, "", "", "full", false, key)
	if err != nil || replay.ID != first.ID {
		t.Fatalf("live replay must return the original order: %+v err=%v", replay, err)
	}
	// Sweeper expires it (stock released). The same key must now create a new order.
	if !ExpireOrder(ctx, db, first) {
		t.Fatal("expected order to expire")
	}
	fresh, stockErr, err := handler.PlaceOrder(ctx, "user-a", []models.CartItem{item}, models.Address{Phone: "9999999999"}, "", "", "full", false, key)
	if err != nil || stockErr != nil {
		t.Fatalf("retry after expiry failed: err=%v stock=%v", err, stockErr)
	}
	if fresh.ID == first.ID || fresh.Status != "placed" {
		t.Fatalf("retry returned the dead order instead of a fresh one: %+v", fresh)
	}
	var stored models.Product
	if err := db.Collection("products").FindOne(ctx, bson.M{"_id": product.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Stock != 4 {
		t.Fatalf("stock after expire+retry = %d, want 4", stored.Stock)
	}
	if stored.Version != 3 {
		t.Fatalf("product version after reserve/release/reserve = %d, want 3", stored.Version)
	}
}

func reconcileRequest(t *testing.T, handler *Handler, orderID string, body map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/admin/orders/:id/reconcile-refund", handler.ReconcileRefund)
	payload, _ := json.Marshal(body)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/admin/orders/"+orderID+"/reconcile-refund", bytes.NewReader(payload)))
	return recorder
}

func TestReconcileRefundRecordsProviderConfirmedRefund(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	now := time.Now()
	_, err := db.Collection("orders").InsertOne(ctx, bson.M{
		"_id": "locked-order", "status": "cancelled", "payment_status": "refund_pending", "payment_id": "pay_1",
		"total": 5000, "refund_requested_amount": 5000, "refund_processing": true, "refund_reconciliation_required": true,
		"refund_reconciliation_error": "timeout", "created_at": now, "updated_at": now,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{}}
	if rec := reconcileRequest(t, handler, "locked-order", map[string]interface{}{"outcome": "refunded"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing provider refund id should be rejected, got %d %s", rec.Code, rec.Body.String())
	}
	rec := reconcileRequest(t, handler, "locked-order", map[string]interface{}{"outcome": "refunded", "provider_refund_id": "rfnd_manual_1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile failed: %d %s", rec.Code, rec.Body.String())
	}
	var stored models.Order
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": "locked-order"}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.PaymentStatus != "refunded" || stored.RefundAmount != 5000 || stored.RefundID != "rfnd_manual_1" || len(stored.Refunds) != 1 {
		t.Fatalf("provider refund was not recorded: %+v", stored)
	}
	if stored.RefundProcessing || stored.RefundReconciliationRequired || stored.RefundReconciliationError != "" {
		t.Fatalf("refund lock was not cleared: %+v", stored)
	}
	// Replaying the same provider refund must not double count.
	if again := reconcileRequest(t, handler, "locked-order", map[string]interface{}{"outcome": "refunded", "provider_refund_id": "rfnd_manual_1"}); again.Code != http.StatusConflict {
		t.Fatalf("duplicate reconcile returned %d, want 409", again.Code)
	}
}

func TestReconcileRefundNotRefundedReleasesLockForRetry(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	now := time.Now()
	_, err := db.Collection("orders").InsertOne(ctx, bson.M{
		"_id": "retry-order", "status": "cancelled", "payment_status": "refund_pending", "payment_id": "pay_2",
		"total": 7000, "refund_requested_amount": 7000, "refund_processing": true, "refund_reconciliation_required": true,
		"created_at": now, "updated_at": now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("payments").InsertOne(ctx, bson.M{"_id": "payment-2", "order_id": "retry-order", "status": "refund_processing"}); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{}}
	if rec := reconcileRequest(t, handler, "retry-order", map[string]interface{}{"outcome": "not_refunded"}); rec.Code != http.StatusOK {
		t.Fatalf("release failed: %d %s", rec.Code, rec.Body.String())
	}
	var stored models.Order
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": "retry-order"}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.RefundProcessing || stored.RefundReconciliationRequired || stored.PaymentStatus != "refund_pending" || stored.RefundAmount != 0 {
		t.Fatalf("lock release changed money state or left lock: %+v", stored)
	}
	var payment bson.M
	if err := db.Collection("payments").FindOne(ctx, bson.M{"_id": "payment-2"}).Decode(&payment); err != nil {
		t.Fatal(err)
	}
	if payment["status"] != "paid" {
		t.Fatalf("payment claim was not released: %#v", payment)
	}
	// The retry path now accepts the refund claim again.
	claim, err := db.Collection("orders").UpdateOne(ctx,
		bson.M{"_id": "retry-order", "refund_processing": bson.M{"$ne": true}, "refund_reconciliation_required": bson.M{"$ne": true}},
		bson.M{"$set": bson.M{"refund_processing": true}})
	if err != nil || claim.MatchedCount != 1 {
		t.Fatalf("refund claim could not be re-acquired after release: matched=%d err=%v", claim.MatchedCount, err)
	}
	if rec := reconcileRequest(t, handler, "retry-order", map[string]interface{}{"outcome": "not_refunded"}); rec.Code != http.StatusOK {
		t.Fatalf("reconcile should still work while only refund_processing is set: %d", rec.Code)
	}
	if rec := reconcileRequest(t, handler, "retry-order", map[string]interface{}{"outcome": "not_refunded"}); rec.Code != http.StatusConflict {
		t.Fatalf("reconcile without a pending lock returned %d, want 409", rec.Code)
	}
}

func TestDeadOrderWithLateCaptureIsRefundEligible(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	now := time.Now()
	_, err := db.Collection("orders").InsertOne(ctx, bson.M{
		"_id": "dead-captured", "status": "abandoned", "payment_status": "refund_pending", "payment_id": "pay_3",
		"total": 3000, "refund_requested_amount": 3000, "created_at": now, "updated_at": now,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{}}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/admin/orders/:id/refund-eligibility", handler.RefundEligibility)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/admin/orders/dead-captured/refund-eligibility", nil))
	var body map[string]interface{}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["eligible"] != true || body["online_refundable"] != float64(3000) {
		t.Fatalf("abandoned order with captured payment must be refundable: %#v", body)
	}
}

func TestAuthenticatedOrderRejectsInvalidOptionalEmail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &Handler{}
	router := gin.New()
	router.POST("/orders", func(c *gin.Context) { c.Set("user_id", "user-1"); handler.Create(c) })
	body, _ := json.Marshal(map[string]interface{}{
		"shipping_address": map[string]interface{}{
			"name": "Customer", "email": "invalid", "line1": "1 Test Road", "city": "Faridabad", "state": "Haryana", "pincode": "121003", "phone": "9999999999",
		},
		"payment_plan": "full",
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/orders", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "auth-email-test-123456")
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("invalid email returned %d, want 400: %s", recorder.Code, recorder.Body.String())
	}
}

func TestPlaceOrderPreservesCheckoutEmail(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	product := models.Product{ID: "email-product", Name: "Switch", Category: "test", Price: 5000, Stock: 2, SKU: "EMAIL-1", IsActive: true, Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("products").InsertOne(ctx, product); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{PartialPaymentEnabled: false}}
	address := models.Address{Name: "Customer", Email: "customer@example.com", Line1: "1 Email Road", City: "Faridabad", State: "Haryana", Pincode: "121003", Phone: "9999999999"}
	created, stock, err := handler.PlaceOrder(ctx, "user-email", []models.CartItem{{ProductID: product.ID, Name: product.Name, Price: product.Price, Quantity: 1}}, address, "", "", "full", false, "email-order-key-123456")
	if err != nil || stock != nil {
		t.Fatalf("place order failed: err=%v stock=%v", err, stock)
	}
	if created.ShippingAddress.Email != address.Email {
		t.Fatalf("order email = %q, want %q", created.ShippingAddress.Email, address.Email)
	}
	var stored models.Order
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": created.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.ShippingAddress.Email != address.Email {
		t.Fatalf("stored order email = %q, want %q", stored.ShippingAddress.Email, address.Email)
	}
}
