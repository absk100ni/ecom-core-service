package coupon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"ecom-core-service/internal/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestParseCouponExpiryAcceptsDateAndTimestamp(t *testing.T) {
	date, err := parseCouponExpiry("2030-01-15")
	if err != nil {
		t.Fatal(err)
	}
	if date.In(couponExpiryZone).Format("2006-01-02 15:04:05") != "2030-01-15 23:59:59" {
		t.Fatalf("date-only expiry should run to end of day IST, got %s", date.In(couponExpiryZone))
	}
	stamp, err := parseCouponExpiry("2030-01-15T10:00:00Z")
	if err != nil || !stamp.Equal(time.Date(2030, 1, 15, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("RFC3339 expiry not parsed: %v %v", stamp, err)
	}
	if empty, err := parseCouponExpiry(""); err != nil || !empty.IsZero() {
		t.Fatalf("empty expiry should be zero: %v %v", empty, err)
	}
	if _, err := parseCouponExpiry("next week"); err == nil {
		t.Fatal("garbage expiry must be rejected")
	}
}

func couponTestDB(t *testing.T) *mongo.Database {
	uri := os.Getenv("OPS_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set OPS_TEST_MONGO_URI for Mongo-backed coupon tests")
	}
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("coupon_test_" + uuid.NewString())
	t.Cleanup(func() { _ = db.Drop(context.Background()); _ = client.Disconnect(context.Background()) })
	return db
}

func serve(handler *Handler, method, path string, body interface{}) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/admin/coupons", handler.Create)
	router.GET("/admin/coupons", handler.List)
	router.PUT("/admin/coupons/:id", handler.Update)
	router.DELETE("/admin/coupons/:id", handler.Delete)
	router.POST("/coupons/validate", handler.Validate)
	payload, _ := json.Marshal(body)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, path, bytes.NewReader(payload)))
	return recorder
}

func TestDeletedCouponIsHiddenAndCannotValidate(t *testing.T) {
	db := couponTestDB(t)
	handler := NewHandler(db)
	created := serve(handler, http.MethodPost, "/admin/coupons", map[string]interface{}{
		"code": "REMOVE10", "type": "percentage", "value": 10, "usage_limit": 10, "expires_at": "2031-06-30", "is_active": true,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", created.Code, created.Body.String())
	}
	var coupon models.Coupon
	if err := json.Unmarshal(created.Body.Bytes(), &coupon); err != nil {
		t.Fatal(err)
	}
	deleted := serve(handler, http.MethodDelete, "/admin/coupons/"+coupon.ID, nil)
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete failed: %d %s", deleted.Code, deleted.Body.String())
	}
	listed := serve(handler, http.MethodGet, "/admin/coupons", nil)
	var listBody struct {
		Coupons []models.Coupon `json:"coupons"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &listBody); err != nil {
		t.Fatal(err)
	}
	for _, visible := range listBody.Coupons {
		if visible.ID == coupon.ID {
			t.Fatal("deleted coupon remained visible in the admin list")
		}
	}
	validated := serve(handler, http.MethodPost, "/coupons/validate", map[string]interface{}{"code": coupon.Code, "subtotal": 20000})
	if validated.Code != http.StatusNotFound {
		t.Fatalf("deleted coupon remained valid: %d %s", validated.Code, validated.Body.String())
	}
	var stored models.Coupon
	if err := db.Collection("coupons").FindOne(context.Background(), bson.M{"_id": coupon.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.DeletedAt == nil || stored.IsActive {
		t.Fatalf("coupon was not archived safely: %+v", stored)
	}
}

func TestAdminCouponLifecycleStaysCheckoutCompatible(t *testing.T) {
	db := couponTestDB(t)
	handler := NewHandler(db)

	// The admin form sends a plain date and a blank (0) usage limit.
	created := serve(handler, http.MethodPost, "/admin/coupons", map[string]interface{}{
		"code": "scan10", "type": "percentage", "value": 10, "min_order": 1000, "max_discount": 0, "usage_limit": 0, "expires_at": "2031-06-30", "is_active": true,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create with date-only expiry failed: %d %s", created.Code, created.Body.String())
	}
	var coupon models.Coupon
	if err := json.Unmarshal(created.Body.Bytes(), &coupon); err != nil {
		t.Fatal(err)
	}
	if coupon.Code != "SCAN10" || coupon.UsageLimit != 1000 || coupon.ExpiresAt.IsZero() {
		t.Fatalf("defaults not applied: %+v", coupon)
	}

	// Editing through the admin form must keep the stored expiry a real date.
	updated := serve(handler, http.MethodPut, "/admin/coupons/"+coupon.ID, map[string]interface{}{
		"code": "SCAN10", "type": "percentage", "value": 15, "min_order": 1000, "max_discount": 0, "usage_limit": 0, "expires_at": "2031-07-31", "is_active": true,
	})
	if updated.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", updated.Code, updated.Body.String())
	}
	var raw bson.M
	if err := db.Collection("coupons").FindOne(context.Background(), bson.M{"_id": coupon.ID}).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	if _, isDate := raw["expires_at"].(primitive.DateTime); !isDate {
		t.Fatalf("expires_at must be stored as a BSON date, got %T", raw["expires_at"])
	}
	if raw["usage_limit"] != int32(1000) && raw["usage_limit"] != int64(1000) {
		t.Fatalf("blank usage limit must keep the previous limit, got %#v", raw["usage_limit"])
	}

	// Checkout validation and the order-create filter both still match.
	validated := serve(handler, http.MethodPost, "/coupons/validate", map[string]interface{}{"code": "scan10", "subtotal": 20000})
	if validated.Code != http.StatusOK {
		t.Fatalf("validate failed after edit: %d %s", validated.Code, validated.Body.String())
	}
	var body map[string]interface{}
	_ = json.Unmarshal(validated.Body.Bytes(), &body)
	if body["discount"] != float64(3000) {
		t.Fatalf("15%% of 20000 should be 3000, got %#v", body["discount"])
	}
	count, err := db.Collection("coupons").CountDocuments(context.Background(), bson.M{
		"code": "SCAN10", "is_active": true, "min_order": bson.M{"$lte": 20000},
		"expires_at": bson.M{"$gt": time.Now()}, "$expr": bson.M{"$lt": []interface{}{"$used_count", "$usage_limit"}},
	})
	if err != nil || count != 1 {
		t.Fatalf("order-create coupon filter does not match the edited coupon: count=%d err=%v", count, err)
	}

	// Corrupting writes are rejected instead of stored.
	if rec := serve(handler, http.MethodPut, "/admin/coupons/"+coupon.ID, map[string]interface{}{"expires_at": "soon"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("garbage expiry accepted: %d", rec.Code)
	}
	if rec := serve(handler, http.MethodPut, "/admin/coupons/"+coupon.ID, map[string]interface{}{"value": 150}); rec.Code != http.StatusBadRequest {
		t.Fatalf("percentage above 100 accepted: %d", rec.Code)
	}
	if rec := serve(handler, http.MethodPost, "/admin/coupons", map[string]interface{}{"code": "OLD", "type": "fixed", "value": 500, "expires_at": "2020-01-01"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("past expiry accepted on create: %d", rec.Code)
	}
}
