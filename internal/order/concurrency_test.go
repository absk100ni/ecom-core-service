package order

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func concurrencyDB(t *testing.T) *mongo.Database {
	uri := os.Getenv("OPS_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set OPS_TEST_MONGO_URI for Mongo concurrency tests")
	}
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("order_concurrency_" + uuid.NewString())
	t.Cleanup(func() { _ = db.Drop(context.Background()); _ = client.Disconnect(context.Background()) })
	return db
}

func TestOneStockAllowsExactlyOneConcurrentReservation(t *testing.T) {
	db := concurrencyDB(t)
	product := models.Product{ID: "product-1", Name: "Last Item", Category: "test", Price: 10000, Stock: 1, SKU: "LAST-1", IsActive: true, Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("products").InsertOne(context.Background(), product); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{PartialPaymentEnabled: false}}
	item := models.CartItem{ProductID: product.ID, Name: product.Name, Price: product.Price, Quantity: 1}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for index := 0; index < 20; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			order, _, stock, err := handler.buildOrder(context.Background(), "user", []models.CartItem{item}, models.Address{}, "", "", "full", false, uuid.NewString())
			if err == nil && stock == nil && order != nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("successful reservations = %d, want 1", successes.Load())
	}
	var stored models.Product
	if err := db.Collection("products").FindOne(context.Background(), bson.M{"_id": product.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Stock != 0 {
		t.Fatalf("remaining stock = %d, want 0", stored.Stock)
	}
}

func TestOrderTaxSnapshotFollowsRegistrationMode(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	products := []interface{}{
		models.Product{ID: "non-gst-product", Name: "Non GST Light", Category: "test", Price: 10000, Stock: 1, SKU: "NG-1", IsActive: true, GSTPercent: 18, HSNCode: "9405", Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		models.Product{ID: "gst-product", Name: "GST Light", Category: "test", Price: 10000, Stock: 1, SKU: "GST-1", IsActive: true, GSTPercent: 18, HSNCode: "9405", Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}
	if _, err := db.Collection("products").InsertMany(ctx, products); err != nil {
		t.Fatal(err)
	}

	nonGSTHandler := &Handler{db: db, cfg: &config.Config{BusinessGSTRegistered: false, PartialPaymentEnabled: false}}
	nonGSTOrder, _, _, err := nonGSTHandler.buildOrder(ctx, "user", []models.CartItem{{ProductID: "non-gst-product", Name: "Non GST Light", Price: 10000, Quantity: 1}}, models.Address{}, "", "", "full", false, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if nonGSTOrder.Items[0].GSTPercent != 0 || nonGSTOrder.Items[0].HSNCode != "" {
		t.Fatalf("non-GST order retained tax metadata: %+v", nonGSTOrder.Items[0])
	}

	gstHandler := &Handler{db: db, cfg: &config.Config{BusinessGSTRegistered: true, PartialPaymentEnabled: false}}
	gstOrder, _, _, err := gstHandler.buildOrder(ctx, "user", []models.CartItem{{ProductID: "gst-product", Name: "GST Light", Price: 10000, Quantity: 1}}, models.Address{}, "", "", "full", false, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if gstOrder.Items[0].GSTPercent != 18 || gstOrder.Items[0].HSNCode != "9405" {
		t.Fatalf("registered order lost tax metadata: %+v", gstOrder.Items[0])
	}
}

func TestArchiveDeadOrdersRetainsReconciliationEvidence(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour)
	_, err := db.Collection("orders").InsertMany(ctx, []interface{}{
		bson.M{"_id": "expired-old", "status": "expired", "updated_at": old, "payment_id": "pay_late", "stock_released": true},
		bson.M{"_id": "abandoned-old", "status": "abandoned", "updated_at": old, "coupon_released": true},
		bson.M{"_id": "expired-new", "status": "expired", "updated_at": time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	count, err := archiveDeadOrders(ctx, db, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("archived count = %d, want 2", count)
	}
	var retained bson.M
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": "expired-old"}).Decode(&retained); err != nil {
		t.Fatalf("archived order was deleted: %v", err)
	}
	if retained["payment_id"] != "pay_late" || retained["archived_at"] == nil {
		t.Fatalf("reconciliation evidence not retained: %#v", retained)
	}
	if again, err := archiveDeadOrders(ctx, db, time.Now().Add(-24*time.Hour)); err != nil || again != 0 {
		t.Fatalf("archive must be idempotent, count=%d err=%v", again, err)
	}
}

func TestAutoRefundTimeoutKeepsClaimLocked(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	order := models.Order{ID: "refund-order", PaymentStatus: "refund_pending", PaymentID: "pay_123", Total: 5000, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("orders").InsertOne(ctx, order); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	handler := &Handler{db: db, cfg: &config.Config{}, refundPayment: func(string, int) (string, error) {
		calls.Add(1)
		return "", context.DeadlineExceeded
	}}
	handler.attemptAutoRefund(ctx, &order, order.Total)
	handler.attemptAutoRefund(ctx, &order, order.Total)
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", calls.Load())
	}
	var stored bson.M
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": order.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored["refund_processing"] != true || stored["refund_reconciliation_required"] != true {
		t.Fatalf("ambiguous refund claim was not locked: %#v", stored)
	}
}

func TestSameIdempotencyKeyDoesNotCrossCustomerBoundary(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	product := models.Product{ID: "shared-product", Name: "Switch", Category: "test", Price: 5000, Stock: 2, SKU: "SW-1", IsActive: true, Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("products").InsertOne(ctx, product); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{PartialPaymentEnabled: false}}
	item := models.CartItem{ProductID: product.ID, Name: product.Name, Price: product.Price, Quantity: 1}
	key := "same-key-1234567890"
	first, _, err := handler.PlaceOrder(ctx, "user-a", []models.CartItem{item}, models.Address{Phone: "9999999999"}, "", "", "full", false, key)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := handler.PlaceOrder(ctx, "user-b", []models.CartItem{item}, models.Address{Phone: "8888888888"}, "", "", "full", false, key)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID || first.UserID == second.UserID {
		t.Fatalf("idempotency response crossed customer boundary: first=%+v second=%+v", first, second)
	}
}

func TestLegacyIdempotencyOrderIsBackfilledOnlyForOwner(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	legacy := models.Order{ID: "legacy-order", UserID: "user-a", IdempotencyKey: "legacy-key-123456", Status: "placed", PaymentStatus: "pending", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("orders").InsertOne(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{PartialPaymentEnabled: false}}
	found, ok := handler.findIdempotentOrder(ctx, legacy.IdempotencyKey, "user:user-a", "user-a", false, "")
	if !ok || found.ID != legacy.ID {
		t.Fatalf("legacy owner did not recover its order: found=%+v ok=%v", found, ok)
	}
	if leaked, ok := handler.findIdempotentOrder(ctx, legacy.IdempotencyKey, "user:user-b", "user-b", false, ""); ok || leaked != nil {
		t.Fatalf("legacy order leaked to another owner: %+v", leaked)
	}
	var stored models.Order
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": legacy.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.IdempotencyOwner != "user:user-a" {
		t.Fatalf("legacy owner was not backfilled: %+v", stored)
	}
}

func TestCompletedReturnValueCapsRefundToReturnedLines(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	order := models.Order{ID: "return-value-order", Subtotal: 20000, Discount: 2000, Total: 18000, Items: []models.OrderItem{{ProductID: "p1", Quantity: 2, Price: 10000}}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("orders").InsertOne(ctx, order); err != nil {
		t.Fatal(err)
	}
	request := models.ReturnRequest{ID: "completed-return", OrderID: order.ID, Type: "return", Status: "completed", Items: []models.ReturnItem{{ProductID: "p1", Qty: 1}}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("return_requests").InsertOne(ctx, request); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{}}
	value, found, err := handler.completedReturnValue(ctx, &order)
	if err != nil || !found {
		t.Fatalf("completedReturnValue found=%v err=%v", found, err)
	}
	if value != 9000 {
		t.Fatalf("return value=%d, want 9000", value)
	}
}

func TestZeroAdvancePartialPlanIsRejected(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	product := models.Product{ID: "cod-product", Name: "Switch", Category: "test", Price: 5000, Stock: 1, SKU: "COD-1", IsActive: true, Variants: []models.Variant{}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("products").InsertOne(ctx, product); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{PartialPaymentEnabled: true, PartialPaymentDefaultPercent: 0, AllowFullCOD: false}}
	_, _, _, err := handler.buildOrder(ctx, "user", []models.CartItem{{ProductID: product.ID, Name: product.Name, Price: product.Price, Quantity: 1}}, models.Address{}, "", "", "partial", false, "key-123456789012")
	if !errors.Is(err, ErrFullCODDisabled) {
		t.Fatalf("error = %v, want ErrFullCODDisabled", err)
	}
}

func TestFailedStockReleaseRollsBackAndRaisesReconciliation(t *testing.T) {
	db := concurrencyDB(t)
	ctx := context.Background()
	product := models.Product{ID: "restored-product", Name: "Switch", Category: "test", Price: 5000, Stock: 0, SKU: "SW-2", IsActive: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("products").InsertOne(ctx, product); err != nil {
		t.Fatal(err)
	}
	order := models.Order{ID: "release-order", Items: []models.OrderItem{{ProductID: product.ID, Quantity: 1}, {ProductID: "missing-product", Quantity: 1}}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := db.Collection("orders").InsertOne(ctx, order); err != nil {
		t.Fatal(err)
	}
	ReleaseStock(ctx, db, &order)
	var storedProduct models.Product
	if err := db.Collection("products").FindOne(ctx, bson.M{"_id": product.ID}).Decode(&storedProduct); err != nil {
		t.Fatal(err)
	}
	if storedProduct.Stock != 0 {
		t.Fatalf("partial stock release was not rolled back: stock=%d", storedProduct.Stock)
	}
	var storedOrder bson.M
	if err := db.Collection("orders").FindOne(ctx, bson.M{"_id": order.ID}).Decode(&storedOrder); err != nil {
		t.Fatal(err)
	}
	if storedOrder["stock_released"] == true || storedOrder["stock_release_reconciliation_required"] != true {
		t.Fatalf("failed release was not made visible: %#v", storedOrder)
	}
}
