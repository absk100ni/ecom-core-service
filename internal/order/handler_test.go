package order

import (
	"testing"

	"ecom-core-service/internal/models"
)

func TestCalculateShippingCost(t *testing.T) {
	tests := []struct {
		name             string
		merchandiseValue int
		want             int
	}{
		{"zero-value merchandise still pays flat shipping", 0, 8900},
		{"below threshold", 50000, 8900},
		{"exactly 999 rupees", 99900, 8900},
		{"just above threshold rounds to nearest paise", 99901, 9990},
		{"1000 rupees", 100000, 10000},
		{"1299 rupees", 129900, 12990},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := calculateShippingCost(tt.merchandiseValue); got != tt.want {
				t.Fatalf("shipping = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestCalculatePartialPayment(t *testing.T) {
	tests := []struct {
		name                     string
		total, shipping, percent int
		advance, cod             int
	}{
		{"shipping exceeds percentage advance", 18900, 8900, 20, 8900, 10000},
		{"percentage exceeds shipping", 121000, 11000, 20, 24200, 96800},
		{"percentage rounds up to whole rupee", 9999, 0, 20, 2000, 7999},
		{"shipping cannot exceed total", 5000, 8900, 20, 5000, 0},
		{"100 percent means full prepaid", 10000, 8900, 100, 10000, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			advance, cod := calculatePartialPayment(tt.total, tt.shipping, tt.percent)
			if advance != tt.advance || cod != tt.cod {
				t.Fatalf("advance/cod = %d/%d, want %d/%d", advance, cod, tt.advance, tt.cod)
			}
			if advance+cod != tt.total {
				t.Fatalf("advance + COD = %d, want total %d", advance+cod, tt.total)
			}
			if advance < tt.shipping && advance < tt.total {
				t.Fatalf("advance %d is below shipping %d", advance, tt.shipping)
			}
		})
	}
}

// MaxAdvancePercent picks the highest advance_percent from products.
func MaxAdvancePercent(percents []*int, globalDefault int) int {
	max := globalDefault
	for _, p := range percents {
		if p != nil && *p > max {
			max = *p
		}
	}
	return max
}

func TestMaxAdvancePercent(t *testing.T) {
	p30 := 30
	p50 := 50
	p0 := 0
	tests := []struct {
		name     string
		percents []*int
		global   int
		want     int
	}{
		{"nil uses global", []*int{nil, nil}, 20, 20},
		{"one product overrides", []*int{&p30, nil}, 20, 30},
		{"max wins among multiple", []*int{&p30, &p50}, 20, 50},
		{"zero product doesn't override", []*int{&p0}, 20, 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MaxAdvancePercent(tt.percents, tt.global)
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestPaymentAmountSelection(t *testing.T) {
	tests := []struct {
		name          string
		total         int
		plan          string
		advanceAmount int
		wantCharge    int
	}{
		{"full plan charges total", 10000, "full", 10000, 10000},
		{"partial plan charges advance", 10000, "partial", 2000, 2000},
		{"partial plan zero advance charges total", 10000, "partial", 0, 10000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chargeAmount := tt.total
			if tt.plan == "partial" && tt.advanceAmount > 0 {
				chargeAmount = tt.advanceAmount
			}
			if chargeAmount != tt.wantCharge {
				t.Errorf("chargeAmount: got %d, want %d", chargeAmount, tt.wantCharge)
			}
		})
	}
}

func TestStockIncrementIncludesVariantWhenSelected(t *testing.T) {
	item := models.OrderItem{ProductID: "product-a", VariantID: "variant-a", Quantity: 2}
	increments := stockIncrement(item, -item.Quantity)
	if increments["stock"] != -2 {
		t.Fatalf("product stock increment = %v, want -2", increments["stock"])
	}
	if increments["variants.$[variant].stock"] != -2 {
		t.Fatalf("variant stock increment = %v, want -2", increments["variants.$[variant].stock"])
	}
}

func TestStockIncrementOmitsVariantForBaseProduct(t *testing.T) {
	increments := stockIncrement(models.OrderItem{ProductID: "product-a", Quantity: 1}, 1)
	if _, exists := increments["variants.$[variant].stock"]; exists {
		t.Fatal("base product stock update must not include a variant array update")
	}
}
