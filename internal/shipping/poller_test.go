package shipping

import (
	"testing"
	"time"

	"ecom-core-service/internal/models"
)

func TestNormalizeProviderStatus(t *testing.T) {
	tests := []struct {
		raw, want string
		terminal  bool
	}{
		{"Pickup Pending", "booked", false},
		{"In Transit", "in_transit", false},
		{"Out For Delivery", "out_for_delivery", false},
		{"Delivery Failed", "delivery_failed", false},
		{"Undelivered", "delivery_failed", false},
		{"Delivered", "delivered", true},
		{"RTO In-Transit", "rto_in_transit", false},
		{"RTO Delivered", "rto_delivered", true},
		{"Cancelled", "cancelled", true},
	}
	for _, test := range tests {
		got, terminal := normalizeProviderStatus(test.raw)
		if got != test.want || terminal != test.terminal {
			t.Errorf("%q => %q/%v, want %q/%v", test.raw, got, terminal, test.want, test.terminal)
		}
	}
}

func TestAssignmentSyncAndOnDemandFreshness(t *testing.T) {
	if assignmentWakeInterval != 5*time.Minute || assignmentSyncInterval != 10*time.Minute {
		t.Fatal("manual assignment sync cadence changed unexpectedly")
	}
	if customerSnapshotFreshness != 15*time.Minute {
		t.Fatal("customer Shipmozo snapshot cache must remain 15 minutes")
	}
	if assignmentBackoff(1) != 30*time.Minute || assignmentBackoff(4) != 4*time.Hour || assignmentBackoff(20) != 4*time.Hour {
		t.Fatal("unexpected assignment backoff schedule")
	}
}

func TestCustomerSnapshotRefreshIsOnDemandAndCached(t *testing.T) {
	now := time.Now()
	fresh := now.Add(-5 * time.Minute)
	stale := now.Add(-20 * time.Minute)
	tests := []struct {
		name     string
		shipment models.Shipment
		want     bool
	}{
		{"never fetched", models.Shipment{}, true},
		{"fresh cache", models.Shipment{LastTrackingPollAt: &fresh}, false},
		{"stale cache", models.Shipment{LastTrackingPollAt: &stale}, true},
		{"terminal never refreshes", models.Shipment{LastTrackingPollAt: &stale, TrackingTerminal: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRefreshCustomerSnapshot(&tt.shipment, now); got != tt.want {
				t.Fatalf("refresh = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCustomerTrackingStatusUsesThreeStates(t *testing.T) {
	tests := []struct {
		providerStatus string
		storedStatus   string
		want           string
	}{
		{"Pickup Pending", "booked", "order_placed"},
		{"In Transit", "in_transit", "order_placed"},
		{"Out For Delivery", "out_for_delivery", "out_for_delivery"},
		{"Delivered", "delivered", "delivered"},
		{"", "delivered", "delivered"},
		{"Delivery Failed", "delivery_failed", "order_placed"},
	}
	for _, tt := range tests {
		shipment := models.Shipment{ProviderStatus: tt.providerStatus, Status: tt.storedStatus}
		if got := customerTrackingStatus(&shipment); got != tt.want {
			t.Errorf("provider=%q stored=%q => %q, want %q", tt.providerStatus, tt.storedStatus, got, tt.want)
		}
	}
}

func TestMergeTrackingEventsIsIdempotent(t *testing.T) {
	timestamp := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	event := models.TrackingEvent{Status: "in_transit", Description: "At hub", Timestamp: timestamp}
	merged := mergeTrackingEvents([]models.TrackingEvent{event}, []models.TrackingEvent{event, {Status: "out_for_delivery", Description: "Vehicle dispatched", Timestamp: timestamp.Add(time.Hour)}})
	if len(merged) != 2 {
		t.Fatalf("merged events = %d, want 2", len(merged))
	}
}

func TestRateRequestForOrderUsesActualPackageAndPayment(t *testing.T) {
	order := &models.Order{Total: 200000, CODAmount: 50000, ShippingAddress: models.Address{Pincode: "121003"}, Items: []models.OrderItem{{Weight: 800, LengthCM: 20, WidthCM: 15, HeightCM: 10, Quantity: 2}, {Weight: 200, LengthCM: 8, WidthCM: 7, HeightCM: 3, Quantity: 1}}}
	request := rateRequestForOrder(order)
	if request.PaymentType != "COD" || request.CODAmountPaise != 50000 || request.OrderAmountPaise != 200000 {
		t.Fatalf("payment quote = %+v", request)
	}
	if request.WeightGrams != 1800 || request.LengthCM != 20 || request.WidthCM != 15 || request.HeightCM != 23 {
		t.Fatalf("package quote = %+v", request)
	}
}
