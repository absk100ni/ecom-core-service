package shipping

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Conformance tests against the documented Shipping API v1 spec
// (request shapes per https://shipping-api.com/api/v1?api-docs-v1.json).

func testProvider(baseURL string) CourierProvider {
	return NewShipmozoProvider(&config.Config{
		ShipmozoBaseURL:     baseURL,
		ShipmozoPublicKey:   "pub-test",
		ShipmozoPrivateKey:  "priv-test",
		ShipmozoWarehouseID: "wh-1",
		WarehousePincode:    "400001",
	})
}

func TestShipmozoCreateShipment_TwoStepFlow(t *testing.T) {
	var pushBody, assignBody map[string]interface{}
	var pushAuth [2]string
	calls := []string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/push-order":
			pushAuth[0] = r.Header.Get("public-key")
			pushAuth[1] = r.Header.Get("private-key")
			json.Unmarshal(raw, &pushBody)
			w.Write([]byte(`{"result":1,"message":"ok","data":{"order_id":"SMZ-777"}}`))
		case "/auto-assign-order":
			json.Unmarshal(raw, &assignBody)
			w.Write([]byte(`{"result":1,"data":{"awb_number":"AWB123456","courier_name":"Delhivery"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	p := testProvider(srv.URL)
	res, err := p.CreateShipment(context.Background(), ShipmentRequest{
		OrderNumber:       "ORD-1",
		OrderDate:         time.Date(2026, 8, 30, 0, 0, 0, 0, time.UTC),
		PaymentType:       "COD",
		CODAmountPaise:    119920, // ₹1199.20
		CustomerName:      "Ravi",
		CustomerPhone:     "9876543210",
		Address:           models.Address{Line1: "1 Test Rd", City: "Mumbai", State: "MH", Pincode: "400002"},
		Items:             []models.OrderItem{{Name: "Bulb", SKU: "SKU1", Price: 14900, Quantity: 2, HSNCode: "9405"}},
		ShippingCostPaise: 4900,
		DiscountPaise:     2000,
		WeightGrams:       500,
		LengthCM:          30, WidthCM: 25, HeightCM: 5,
	})
	if err != nil {
		t.Fatalf("CreateShipment: %v", err)
	}
	// Two-step order matters: push first, then assign.
	if len(calls) != 2 || calls[0] != "/push-order" || calls[1] != "/auto-assign-order" {
		t.Fatalf("call sequence = %v", calls)
	}
	if pushAuth[0] != "pub-test" || pushAuth[1] != "priv-test" {
		t.Errorf("auth headers = %v", pushAuth)
	}
	// Spec field names.
	if pushBody["consignee_name"] != "Ravi" || pushBody["consignee_pin_code"] != "400002" {
		t.Errorf("consignee fields wrong: %v", pushBody)
	}
	if pushBody["cod_amount"] != "1199.20" {
		t.Errorf("cod_amount = %v, want string 1199.20", pushBody["cod_amount"])
	}
	if pushBody["weight"].(float64) != 500 {
		t.Errorf("weight = %v, want 500 grams", pushBody["weight"])
	}
	items := pushBody["product_detail"].([]interface{})
	item0 := items[0].(map[string]interface{})
	if item0["sku_number"] != "SKU1" || item0["unit_price"].(float64) != 149.00 || item0["discount"].(float64) != 20.00 || item0["hsn"] != "9405" {
		t.Errorf("product_detail[0] = %v", item0)
	}
	if pushBody["shipping_charges"].(float64) != 49.00 {
		t.Errorf("shipping_charges = %v, want 49.00", pushBody["shipping_charges"])
	}
	// Assign must reference the provider-side id from push response.
	if assignBody["order_id"] != "SMZ-777" {
		t.Errorf("assign order_id = %v, want SMZ-777", assignBody["order_id"])
	}
	if res.AWB != "AWB123456" || res.CourierName != "Delhivery" {
		t.Errorf("result = %+v", res)
	}
	if res.TrackingURL != "https://panel.shipmozo.com/track-order?uid=pub-test&awb=AWB123456" {
		t.Errorf("tracking URL = %q", res.TrackingURL)
	}
}

func TestShipmozoPushOrderOmitsEmptyHSN(t *testing.T) {
	var pushBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &pushBody)
		w.Write([]byte(`{"result":1,"message":"ok","data":{"order_id":"SMZ-778"}}`))
	}))
	defer srv.Close()

	_, err := testProvider(srv.URL).PushOrder(context.Background(), ShipmentRequest{
		OrderNumber: "ORD-NON-GST", OrderDate: time.Now(), PaymentType: "PREPAID",
		CustomerName: "Ravi", CustomerPhone: "9876543210",
		Address:     models.Address{Line1: "1 Test Rd", City: "Mumbai", State: "MH", Pincode: "400002"},
		Items:       []models.OrderItem{{Name: "Bulb", SKU: "SKU1", Price: 14900, Quantity: 1}},
		WeightGrams: 500, LengthCM: 30, WidthCM: 25, HeightCM: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	items := pushBody["product_detail"].([]interface{})
	if _, exists := items[0].(map[string]interface{})["hsn"]; exists {
		t.Fatalf("non-GST item must omit HSN: %v", items[0])
	}
}

func TestShipmozoPublicTrackingURL(t *testing.T) {
	got := shipmozoPublicTrackingURL("public key", "AWB/123")
	want := "https://panel.shipmozo.com/track-order?uid=public+key&awb=AWB%2F123"
	if got != want {
		t.Fatalf("tracking URL = %q, want %q", got, want)
	}
	if shipmozoPublicTrackingURL("", "AWB123") != "" || shipmozoPublicTrackingURL("pub", "") != "" {
		t.Fatal("tracking URL must be empty when the public key or AWB is missing")
	}
}

func TestShipmozoCreateShipment_NoAWBFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"result":1,"message":"ok"}`)) // no awb anywhere
	}))
	defer srv.Close()
	_, err := testProvider(srv.URL).CreateShipment(context.Background(), ShipmentRequest{OrderNumber: "ORD-2", OrderDate: time.Now()})
	if err == nil {
		t.Fatal("expected error when no AWB returned")
	}
}

func TestShipmozoServiceability_RequestShape(t *testing.T) {
	var body map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rate-calculator" || r.Method != "POST" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &body)
		w.Write([]byte(`{"result":"1","message":"Success","data":[{"name":"BlueDart Air","total_charges":55.46}]}`))
	}))
	defer srv.Close()
	quote, err := testProvider(srv.URL).CheckServiceability(context.Background(), RateRequest{DeliveryPincode: "110001", PaymentType: "PREPAID", OrderAmountPaise: 50000, WeightGrams: 500, LengthCM: 10, WidthCM: 10, HeightCM: 10})
	if err != nil || !quote.Serviceable {
		t.Fatalf("serviceability: quote=%+v err=%v", quote, err)
	}
	if body["pickup_pincode"] != "400001" || body["delivery_pincode"] != "110001" {
		t.Errorf("body = %v", body)
	}
	if body["payment_type"] != "PREPAID" {
		t.Errorf("payment_type = %v", body["payment_type"])
	}
	if _, hasDims := body["dimensions"]; !hasDims {
		t.Error("dimensions missing -- API requires it")
	}
}

func TestShipmozoServiceability_NoCouriersMeansNotServiceable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"result":"1","message":"Success","data":[]}`))
	}))
	defer srv.Close()
	quote, err := testProvider(srv.URL).CheckServiceability(context.Background(), RateRequest{DeliveryPincode: "999999", PaymentType: "PREPAID"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if quote.Serviceable {
		t.Error("empty courier list must mean not serviceable")
	}
}

func TestShipmozoTrack_QueryParam(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/track-order" || r.URL.Query().Get("awb_number") != "AWB9" {
			t.Errorf("unexpected %s %s", r.URL.Path, r.URL.RawQuery)
		}
		w.Write([]byte(`{"result":"1","message":"Success","data":{"courier":"Delhivery","expected_delivery_date":"2026-12-01","current_status":"In Transit","status_time":"2026-11-28 10:00:00","scan_detail":[{"status":"In Transit","remark":"Left origin hub","date":"2026-11-28 10:00:00"}]}}`))
	}))
	defer srv.Close()
	snapshot, err := testProvider(srv.URL).Track(context.Background(), "AWB9")
	if err != nil {
		t.Fatalf("track: %v", err)
	}
	if snapshot.CurrentStatus != "In Transit" || snapshot.ExpectedDeliveryDate != "2026-12-01" || snapshot.Courier != "Delhivery" {
		t.Errorf("snapshot header fields = %+v", snapshot)
	}
	if len(snapshot.Events) != 1 || snapshot.Events[0].Status != "In Transit" || snapshot.Events[0].Description != "Left origin hub" {
		t.Errorf("snapshot = %+v", snapshot)
	}
}

func TestShipmozoEnvelopeRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Real shape observed live 2026-08-30: HTTP 200 + result "0" on business failure.
		w.Write([]byte(`{"result":"0","message":"Your profile is under verification","data":[]}`))
	}))
	defer srv.Close()
	_, err := testProvider(srv.URL).CreateShipment(context.Background(), ShipmentRequest{OrderNumber: "ORD-3", OrderDate: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "under verification") {
		t.Fatalf("expected envelope rejection surfaced, got: %v", err)
	}
}

func shippingTestDB(t *testing.T) *mongo.Database {
	uri := os.Getenv("OPS_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set OPS_TEST_MONGO_URI for Mongo-backed shipping tests")
	}
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("shipping_test_" + uuid.NewString())
	t.Cleanup(func() { _ = db.Drop(context.Background()); _ = client.Disconnect(context.Background()) })
	return db
}

func TestVerifyCancellationRefreshesShipmozoBeforeLocalCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get-order-detail/provider-1" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Write([]byte(`{"result":"1","message":"Success","data":[{"order_id":"provider-1","order_status":"CANCELLED"}]}`))
	}))
	defer srv.Close()

	db := shippingTestDB(t)
	order := models.Order{ID: "order-1", ShipmozoOrderID: "provider-1", ShipmozoPushStatus: "courier_assigned"}
	if _, err := db.Collection("orders").InsertOne(context.Background(), order); err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, provider: testProvider(srv.URL)}
	resolved, err := handler.VerifyCancellation(context.Background(), &order)
	if err != nil || !resolved {
		t.Fatalf("resolved=%v err=%v", resolved, err)
	}
	var stored models.Order
	if err := db.Collection("orders").FindOne(context.Background(), bson.M{"_id": order.ID}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.ShipmozoPushStatus != "cancelled" || order.ShipmozoPushStatus != "cancelled" {
		t.Fatalf("cancellation status was not synchronized: stored=%q memory=%q", stored.ShipmozoPushStatus, order.ShipmozoPushStatus)
	}
}

func TestShipmozoGetOrderDetailFindsManualAssignment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get-order-detail/provider-1" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Write([]byte(`{"result":"1","message":"Success","data":[{"order_id":"provider-1","order_status":"ASSIGNED","order_total":"1250.00","collectable_amount":"250.00","total_shipping_charges":"50.00","shipping_details":[{"awb_number":"AWB123","courier_company":"Delhivery"}]}]}`))
	}))
	defer srv.Close()
	detail, err := testProvider(srv.URL).GetOrderDetail(context.Background(), "provider-1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.OrderID != "provider-1" || detail.Status != "ASSIGNED" || detail.AWB != "AWB123" || detail.CourierName != "Delhivery" || detail.OrderTotalPaise != 125000 || detail.CollectableAmountPaise != 25000 || detail.ShippingChargesPaise != 5000 {
		t.Fatalf("unexpected detail: %+v", detail)
	}
}
