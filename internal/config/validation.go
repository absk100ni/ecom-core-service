package config

import (
	"fmt"
	"strings"
)

// Check reports whether a dependency or production requirement is ready.
// Detail must describe the requirement without including credential values.
type Check struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Ready    bool   `json:"ready"`
	Detail   string `json:"detail"`
}

func ProductionChecks(c *Config) []Check {
	gstModeReady := c.BusinessGSTRegisteredSet && c.BusinessGSTRegisteredValid
	invoiceIdentityReady := c.BusinessLegalName != "" && c.BusinessAddress != "" && c.BusinessState != ""
	shippingTaxReady := true
	if c.BusinessGSTRegistered {
		invoiceIdentityReady = invoiceIdentityReady && c.BusinessGSTIN != "" && c.BusinessStateCode != ""
		shippingTaxReady = c.ShippingGSTPercent > 0 && c.ShippingGSTPercent <= 100 && c.ShippingHSNCode != ""
	}
	checks := []Check{
		{Name: "bind_host", Required: true, Ready: c.BindHostSet && c.BindHost != "", Detail: "BIND_HOST must be explicitly configured"},
		{Name: "jwt_secret", Required: true, Ready: len(c.JWTSecret) >= 32 && c.JWTSecret != "dev-secret-key", Detail: "JWT_SECRET must contain at least 32 characters"},
		{Name: "guest_token_secret", Required: true, Ready: len(c.GuestTokenSecret) >= 32 && c.GuestTokenSecret != "dev-guest-secret" && c.GuestTokenSecret != "dev-secret-key" && c.GuestTokenSecret != c.JWTSecret, Detail: "GUEST_TOKEN_SECRET must contain at least 32 characters and differ from JWT_SECRET"},
		{Name: "google_auth", Required: true, Ready: c.GoogleClientID != "", Detail: "GOOGLE_CLIENT_ID is required for Google-only production login"},
		{Name: "cors", Required: true, Ready: explicitHTTPSOrigins(c.CORSOrigins), Detail: "CORS_ORIGINS must list explicit HTTPS origins"},
		{Name: "checkout_control", Required: true, Ready: c.CheckoutEnabledSet, Detail: "CHECKOUT_ENABLED must be explicitly configured in production"},
		{Name: "partial_payment", Required: true, Ready: c.PartialPaymentEnabled && c.PartialPaymentDefaultPercent >= 1 && c.PartialPaymentDefaultPercent <= 100 && !c.AllowFullCOD, Detail: "Launch requires PARTIAL_PAYMENT_ENABLED=true, a 1-100 default advance, and ALLOW_FULL_COD=false"},
		{Name: "shipping", Required: true, Ready: c.ShipmozoPublicKey != "" && c.ShipmozoPrivateKey != "" && c.ShipmozoWarehouseID != "", Detail: "Shipmozo credentials and warehouse are required; tracking uses authenticated polling"},
		{Name: "storage", Required: true, Ready: c.S3Bucket != "" && c.S3Region != "" && c.S3PublicBaseURL != "", Detail: "S3 bucket, region and controlled public CDN origin are required"},
		{Name: "gst_registration_mode", Required: true, Ready: gstModeReady, Detail: "BUSINESS_GST_REGISTERED must be explicitly set to true or false"},
		{Name: "invoice_identity", Required: true, Ready: invoiceIdentityReady, Detail: "Legal name, address and state are required; GSTIN and state code are additionally required when BUSINESS_GST_REGISTERED=true"},
		{Name: "shipping_tax", Required: true, Ready: shippingTaxReady, Detail: "SHIPPING_GST_PERCENT and SHIPPING_HSN_CODE are required only when BUSINESS_GST_REGISTERED=true"},
		{Name: "store_identity", Required: true, Ready: c.StoreName != "" && c.StoreName != "ElectroMart" && strings.HasPrefix(c.StoreURL, "https://") && c.StoreURL != "https://electromart.in", Detail: "STORE_NAME and an explicit HTTPS STORE_URL are required"},
		{Name: "redis", Required: false, Ready: c.RedisAddr != "", Detail: "Redis is optional; the service falls back to process-local controls"},
		{Name: "notifications", Required: false, Ready: c.NotificationURL != "" || c.SMTPHost != "" || c.WhatsAppAccessToken != "", Detail: "At least one notification channel is recommended"},
		{Name: "sentry", Required: false, Ready: c.SentryDSN != "", Detail: "SENTRY_DSN is recommended for production error reporting"},
	}

	paymentReady := false
	paymentDetail := "selected payment gateway credentials and webhook secret are required"
	switch strings.ToLower(c.PaymentGateway) {
	case "razorpay":
		paymentReady = c.RazorpayKeyID != "" && c.RazorpaySecret != "" && c.RazorpayWebhookSecret != ""
	case "stripe":
		paymentReady = false
		paymentDetail = "Stripe production launch is blocked until every order-retry flow supports Stripe"
	case "cashfree":
		paymentReady = false
		paymentDetail = "Cashfree production launch is blocked until provider refund support is implemented"
	default:
		paymentDetail = "PAYMENT_GATEWAY must be razorpay, stripe, or cashfree"
	}
	checks = append(checks, Check{Name: "payment", Required: true, Ready: paymentReady, Detail: paymentDetail})
	return checks
}

func ValidateProduction(c *Config) error {
	if c.Environment != "development" && c.Environment != "test" && c.Environment != "production" {
		return fmt.Errorf("ENVIRONMENT must be exactly development, test, or production")
	}
	if c.Environment != "production" {
		return nil
	}
	var failed []string
	for _, check := range ProductionChecks(c) {
		if check.Required && !check.Ready {
			failed = append(failed, check.Name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("unsafe production configuration: %s", strings.Join(failed, ", "))
	}
	return nil
}

func explicitHTTPSOrigins(value string) bool {
	origins := strings.Split(value, ",")
	if len(origins) == 0 {
		return false
	}
	for _, origin := range origins {
		origin = strings.TrimSpace(origin)
		if origin == "" || origin == "*" || !strings.HasPrefix(origin, "https://") {
			return false
		}
	}
	return true
}
