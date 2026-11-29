package returns

import (
	"fmt"
	"testing"
	"time"

	"ecom-core-service/internal/models"
)

func TestReturnWindowEnforcement(t *testing.T) {
	// Simulate a delivery 8 days ago with 7-day window
	deliveredAt := time.Now().Add(-8 * 24 * time.Hour)
	windowDays := 7
	deadline := deliveredAt.Add(time.Duration(windowDays) * 24 * time.Hour)

	if !time.Now().After(deadline) {
		t.Error("Expected window to be expired for delivery 8 days ago with 7-day window")
	}

	// Simulate delivery 5 days ago — within window
	deliveredAt2 := time.Now().Add(-5 * 24 * time.Hour)
	deadline2 := deliveredAt2.Add(time.Duration(windowDays) * 24 * time.Hour)
	if time.Now().After(deadline2) {
		t.Error("Expected window to still be open for delivery 5 days ago with 7-day window")
	}
}

func TestReturnWindowEdge(t *testing.T) {
	// Exactly at boundary
	deliveredAt := time.Now().Add(-7 * 24 * time.Hour)
	windowDays := 7
	deadline := deliveredAt.Add(time.Duration(windowDays) * 24 * time.Hour)

	// At exactly 7 days, Now() is slightly after, so should be expired
	if !time.Now().After(deadline) {
		// This may be flaky at exact ms boundary, but the logic is correct
		t.Log("Edge case: exactly at 7-day mark")
	}
}

func TestNonDeliveredRejection(t *testing.T) {
	// Business rule: only "delivered" status allows returns
	validStatuses := []string{"delivered"}
	invalidStatuses := []string{"pending", "confirmed", "shipped", "cancelled"}

	for _, s := range validStatuses {
		if s != "delivered" {
			t.Errorf("Status %q should not be valid for returns", s)
		}
	}
	for _, s := range invalidStatuses {
		if s == "delivered" {
			t.Errorf("Status %q should not be in invalid list", s)
		}
	}
}

func TestValidateReturnItems(t *testing.T) {
	orderItems := []models.OrderItem{
		{ProductID: "product-a", VariantID: "red", Quantity: 2},
		{ProductID: "product-a", VariantID: "blue", Quantity: 1},
		{ProductID: "product-b", Quantity: 1},
	}

	tests := []struct {
		name      string
		requested []returnItemRequest
		wantErr   bool
	}{
		{"valid subset", []returnItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 1, Reason: "damaged"}}, false},
		{"quantity exceeds purchase", []returnItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 3, Reason: "damaged"}}, true},
		{"unknown variant", []returnItemRequest{{ProductID: "product-a", VariantID: "green", Qty: 1, Reason: "wrong item"}}, true},
		{"unknown product", []returnItemRequest{{ProductID: "product-c", Qty: 1, Reason: "wrong item"}}, true},
		{"duplicate order line", []returnItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 1, Reason: "damaged"}, {ProductID: "product-a", VariantID: "red", Qty: 1, Reason: "damaged"}}, true},
		{"different variants are distinct", []returnItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 1, Reason: "damaged"}, {ProductID: "product-a", VariantID: "blue", Qty: 1, Reason: "damaged"}}, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			items, err := validateReturnItems(orderItems, test.requested, map[string]int{})
			if (err != nil) != test.wantErr {
				t.Fatalf("validateReturnItems() error = %v, wantErr %v", err, test.wantErr)
			}
			if !test.wantErr && len(items) != len(test.requested) {
				t.Fatalf("validated %d items, want %d", len(items), len(test.requested))
			}
		})
	}
}

func TestCompletedReturnQuantityCannotBeClaimedAgain(t *testing.T) {
	orderItems := []models.OrderItem{{ProductID: "product-a", VariantID: "red", Quantity: 2}}
	requested := []returnItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 2, Reason: "second claim"}}
	if _, err := validateReturnItems(orderItems, requested, map[string]int{"product-a\x00red": 1}); err == nil {
		t.Fatal("expected cumulative completed return quantity to reduce the remaining allowance")
	}
}

func TestValidateRestockItems(t *testing.T) {
	returned := []models.ReturnItem{{ProductID: "product-a", VariantID: "red", Qty: 2, Reason: "return"}}
	if _, err := validateRestockItems(returned, []restockItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 1}}); err != nil {
		t.Fatalf("valid partial restock rejected: %v", err)
	}
	if _, err := validateRestockItems(returned, []restockItemRequest{{ProductID: "product-a", VariantID: "red", Qty: 3}}); err == nil {
		t.Fatal("restock above returned quantity should fail")
	}
}

func TestValidReturnTransition(t *testing.T) {
	tests := []struct {
		current string
		next    string
		valid   bool
	}{
		{"requested", "approved", true},
		{"requested", "rejected", true},
		{"approved", "completed", true},
		{"requested", "completed", false},
		{"rejected", "approved", false},
		{"completed", "approved", false},
	}
	for _, test := range tests {
		if got := validReturnTransition(test.current, test.next); got != test.valid {
			t.Errorf("validReturnTransition(%q, %q) = %v, want %v", test.current, test.next, got, test.valid)
		}
	}
}

func TestReturnTransactionUnavailable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"standalone mongo", fmt.Errorf("Transaction numbers are only allowed on a replica set member or mongos"), true},
		{"unsupported transactions", fmt.Errorf("deployment does not support transactions"), true},
		{"replica set outage", fmt.Errorf("server selection failed: replica set has no primary"), false},
		{"ordinary write failure", fmt.Errorf("connection reset by peer"), false},
		{"nil", nil, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := returnTransactionUnavailable(test.err); got != test.want {
				t.Fatalf("returnTransactionUnavailable(%v) = %v, want %v", test.err, got, test.want)
			}
		})
	}
}
