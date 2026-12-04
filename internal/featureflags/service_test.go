package featureflags

import "testing"

func TestSeededFlagDefaults(t *testing.T) {
	if !seededFlags[FreeShippingBannerEnabled] {
		t.Fatal("shipping pricing banner must default on to preserve current storefront behavior")
	}
	for _, key := range []string{WebsiteMaintenance, PhoneLoginEnabled, GuestCheckoutEnabled} {
		if seededFlags[key] {
			t.Fatalf("safety-sensitive flag %s must default off", key)
		}
	}
}
