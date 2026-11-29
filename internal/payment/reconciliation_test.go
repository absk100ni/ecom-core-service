package payment

import (
	"context"
	"os"
	"testing"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func paymentIntegrationDB(t *testing.T) *mongo.Database {
	uri := os.Getenv("OPS_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set OPS_TEST_MONGO_URI for payment reconciliation tests")
	}
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("payment_reconciliation_" + uuid.NewString())
	t.Cleanup(func() { _ = db.Drop(context.Background()); _ = client.Disconnect(context.Background()) })
	return db
}

func TestCapturedPaymentRetryRepairsPaymentRecord(t *testing.T) {
	db := paymentIntegrationDB(t)
	ctx := context.Background()
	now := time.Now()
	order := models.Order{ID: "order-1", Status: "confirmed", PaymentStatus: "paid", PaymentID: "pay_provider", CreatedAt: now, UpdatedAt: now}
	payment := models.Payment{ID: "payment-1", OrderID: order.ID, RazorpayOrderID: "order_provider", Amount: 5000, Currency: "INR", Method: "razorpay", Status: "created", CreatedAt: now, UpdatedAt: now}
	if _, err := db.Collection("orders").InsertOne(ctx, order); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("payments").InsertOne(ctx, payment); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, cfg: &config.Config{}}
	if !handler.reconcileCapturedPayment(&payment, "pay_provider") {
		t.Fatal("captured payment retry did not reach a durable state")
	}
	var stored models.Payment
	if err := db.Collection("payments").FindOne(ctx, bson.M{"_id": payment.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status != "paid" || stored.RazorpayPaymentID != "pay_provider" {
		t.Fatalf("payment was not repaired: %+v", stored)
	}
}
