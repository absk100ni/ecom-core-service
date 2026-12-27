package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"ecom-core-service/internal/config"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestRegisteredCatalogValidationOnlyGatesEnabledProductionCheckout(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		want bool
	}{
		{"registered production checkout", &config.Config{Environment: "production", CheckoutEnabled: true, BusinessGSTRegistered: true}, true},
		{"checkout disabled for catalog preparation", &config.Config{Environment: "production", CheckoutEnabled: false, BusinessGSTRegistered: true}, false},
		{"non-GST checkout", &config.Config{Environment: "production", CheckoutEnabled: true, BusinessGSTRegistered: false}, false},
		{"development", &config.Config{Environment: "development", CheckoutEnabled: true, BusinessGSTRegistered: true}, false},
		{"nil config", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requiresRegisteredCatalogValidation(tc.cfg); got != tc.want {
				t.Fatalf("requiresRegisteredCatalogValidation() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnalyticsWindowUsesInclusiveISTBusinessDays(t *testing.T) {
	now := time.Date(2026, time.December, 10, 20, 15, 0, 0, time.UTC) // 11 Dec in IST
	start, end := analyticsWindow(now, 7)

	wantStart := time.Date(2026, time.December, 4, 18, 30, 0, 0, time.UTC)
	wantEnd := time.Date(2026, time.December, 11, 18, 30, 0, 0, time.UTC)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("window = [%s, %s), want [%s, %s)", start, end, wantStart, wantEnd)
	}
	if end.Sub(start) != 7*24*time.Hour {
		t.Fatalf("window duration = %s, want 168h", end.Sub(start))
	}
}

func TestAnalyticsWindowDefaultsInvalidDays(t *testing.T) {
	now := time.Date(2026, time.January, 30, 12, 0, 0, 0, time.UTC)
	start, end := analyticsWindow(now, 0)
	if end.Sub(start) != 30*24*time.Hour {
		t.Fatalf("default window duration = %s, want 720h", end.Sub(start))
	}
}

func analyticsTestDB(t *testing.T) *mongo.Database {
	uri := os.Getenv("ANALYTICS_TEST_MONGO_URI")
	if uri == "" {
		uri = os.Getenv("OPS_TEST_MONGO_URI")
	}
	if uri == "" {
		t.Skip("set ANALYTICS_TEST_MONGO_URI for Mongo-backed analytics tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("analytics_test_" + uuid.NewString())
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = db.Drop(cleanup)
		_ = client.Disconnect(cleanup)
	})
	return db
}

func TestRevenueAnalyticsScopesEveryMetricToSelectedPeriod(t *testing.T) {
	db := analyticsTestDB(t)
	now := time.Now()
	_, err := db.Collection("orders").InsertMany(context.Background(), []interface{}{
		bson.M{
			"_id": "current", "created_at": now, "status": "delivered", "payment_status": "paid", "payment_plan": "full", "total": 10000,
			"items": []bson.M{{"name": "Work light", "quantity": 2}, {"name": "Cable", "quantity": 3}},
		},
		bson.M{
			"_id": "outside-window", "created_at": now.AddDate(0, 0, -10), "status": "cancelled", "payment_status": "paid", "payment_plan": "full", "total": 50000,
			"items": []bson.M{{"name": "Old product", "quantity": 9}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/analytics", revenueAnalytics(db))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/analytics?period=7d", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		TotalRevenue     int            `json:"total_revenue"`
		TotalPaidOrders  int            `json:"total_paid_orders"`
		TotalItemsSold   int            `json:"total_items_sold"`
		DailyRevenue     []interface{}  `json:"daily_revenue"`
		StatusBreakdown  map[string]int `json:"status_breakdown"`
		PaymentBreakdown map[string]int `json:"payment_breakdown"`
		TopProducts      []struct {
			Name     string `json:"name"`
			Quantity int    `json:"quantity"`
		} `json:"top_products"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.TotalRevenue != 10000 || body.TotalPaidOrders != 1 || body.TotalItemsSold != 5 {
		t.Fatalf("period summary = revenue %d, orders %d, items %d", body.TotalRevenue, body.TotalPaidOrders, body.TotalItemsSold)
	}
	if len(body.DailyRevenue) != 7 {
		t.Fatalf("daily buckets = %d, want 7", len(body.DailyRevenue))
	}
	if body.StatusBreakdown["delivered"] != 1 || body.StatusBreakdown["cancelled"] != 0 || body.PaymentBreakdown["paid"] != 1 {
		t.Fatalf("period breakdowns are incorrect: statuses=%v payments=%v", body.StatusBreakdown, body.PaymentBreakdown)
	}
	quantities := map[string]int{}
	for _, product := range body.TopProducts {
		quantities[product.Name] = product.Quantity
	}
	if quantities["Work light"] != 2 || quantities["Cable"] != 3 || quantities["Old product"] != 0 {
		t.Fatalf("period top products are incorrect: %v", quantities)
	}
}
