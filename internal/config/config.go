package config

import (
	"os"
	"strings"
)

type Config struct {
	Port        string
	BindHost    string
	BindHostSet bool
	MongoURI    string
	MongoDB     string
	RedisAddr   string
	JWTSecret   string
	Environment string
	CORSOrigins string // comma-separated allowed origins
	LogLevel    string // debug, info, warn, error
	LogFormat   string // "json" or "text"
	// OTP
	OTPService      string
	MSG91AuthKey    string
	MSG91TemplateID string
	// Google Auth
	GoogleClientID string
	// Guest bot protection
	TurnstileSecretKey string
	TurnstileBypass    bool
	// Payment
	PaymentGateway        string // "stripe", "razorpay", or "cashfree"
	StripeSecretKey       string // sk_test_... or sk_live_...
	StripePublishableKey  string // pk_test_... or pk_live_... (returned to clients)
	StripeWebhookSecret   string // whsec_... (verifies webhook signatures)
	RazorpayKeyID         string
	RazorpaySecret        string
	RazorpayWebhookSecret string // dedicated secret for webhook HMAC (Razorpay dashboard → Webhooks)
	CashfreeAppID         string
	CashfreeSecret        string // also used to verify Cashfree webhook signature
	CashfreeEnv           string // "sandbox" or "production"
	CashfreeReturnURL     string // storefront URL Cashfree redirects to after checkout
	// Checkout emergency control
	CheckoutEnabled    bool
	CheckoutEnabledSet bool
	// Partial Payment
	PartialPaymentEnabled        bool
	PartialPaymentDefaultPercent int
	AllowFullCOD                 bool
	// Shipping
	ShipmozoBaseURL      string
	ShipmozoPublicKey    string
	ShipmozoPrivateKey   string
	ShipmozoWarehouseID  string
	ShippingWebhookToken string // shared secret sent as x-api-key on webhooks
	WarehousePincode     string // origin pincode for serviceability/EDD lookups
	// Legacy Shiprocket (removed, backward-compat fallback for webhook token)
	ShiprocketToken string
	// Notification
	NotificationURL string
	// Storage. StorageProvider selects the object store used for product images:
	// "aws" (S3 + CDN origin) or "railway" (Railway Storage Bucket served through
	// the backend media redirect). S3PublicBaseURL is the public image origin for
	// both providers.
	StorageProvider        string
	S3Bucket               string
	S3Region               string
	S3PublicBaseURL        string
	AWSAccessKeyID         string
	AWSSecretAccessKey     string
	AWSSessionToken        string
	StorageBucket          string
	StorageEndpoint        string
	StorageRegion          string
	StorageAccessKeyID     string
	StorageSecretAccessKey string
	StorageURLStyle        string
	// Admin
	AdminEmail    string
	AdminPassword string
	// SMTP (Notification Service)
	SMTPHost     string
	SMTPPort     string
	SMTPUser     string
	SMTPPass     string
	SMTPFrom     string
	SMTPFromName string
	// WhatsApp (Meta Cloud API)
	WhatsAppAccessToken       string
	WhatsAppPhoneNumberID     string
	WhatsAppTemplateLang      string
	WhatsAppTplOrderConfirmed string
	WhatsAppTplOrderShipped   string
	WhatsAppTplRefund         string
	// Store branding
	StoreName string
	StoreURL  string
	// Contact
	ContactNotifyEmail string
	// GST / Invoice
	BusinessGSTRegistered      bool
	BusinessGSTRegisteredSet   bool
	BusinessGSTRegisteredValid bool
	BusinessLegalName          string
	BusinessAddress            string
	BusinessGSTIN              string
	BusinessState              string
	BusinessStateCode          string
	DefaultGSTPercent          int
	DefaultHSNCode             string
	ShippingGSTPercent         int
	ShippingHSNCode            string
	// Returns
	ReturnWindowDays int
	// Order Expiry
	PendingOrderTTLMinutes int
	// Guest Checkout
	GuestTokenSecret string
	// Operations
	OpsMonitorIntervalMinutes int
	OpsShipmentStaleMinutes   int
	OpsRefundStaleMinutes     int
	SentryMaxEventsPerHour    int
	// Sentry
	SentryDSN string
}

func Load() *Config {
	_, bindHostSet := os.LookupEnv("BIND_HOST")
	environment := getEnv("ENVIRONMENT", "development")
	businessGSTRegisteredValue, businessGSTRegisteredSet := os.LookupEnv("BUSINESS_GST_REGISTERED")
	businessGSTRegisteredValue = strings.ToLower(strings.TrimSpace(businessGSTRegisteredValue))
	businessGSTRegisteredValid := !businessGSTRegisteredSet || businessGSTRegisteredValue == "true" || businessGSTRegisteredValue == "false"
	businessGSTRegistered := businessGSTRegisteredValue == "true"
	checkoutValue, checkoutEnabledSet := os.LookupEnv("CHECKOUT_ENABLED")
	checkoutEnabled := checkoutValue == "true"
	if !checkoutEnabledSet {
		checkoutEnabled = environment != "production"
	}
	return &Config{
		Port:                         getEnv("PORT", "8080"),
		BindHost:                     getEnv("BIND_HOST", "127.0.0.1"),
		BindHostSet:                  bindHostSet,
		MongoURI:                     getEnv("MONGO_URI", "mongodb://localhost:27017/ecom"),
		MongoDB:                      getEnv("MONGO_DB", "ecom"),
		RedisAddr:                    getEnv("REDIS_ADDR", "localhost:6379"),
		JWTSecret:                    getEnv("JWT_SECRET", "dev-secret-key"),
		Environment:                  environment,
		CORSOrigins:                  getEnv("CORS_ORIGINS", "*"),
		LogLevel:                     getEnv("LOG_LEVEL", "info"),
		LogFormat:                    getEnv("LOG_FORMAT", "text"),
		OTPService:                   getEnv("OTP_SERVICE", "mock"),
		MSG91AuthKey:                 getEnv("MSG91_AUTH_KEY", ""),
		MSG91TemplateID:              getEnv("MSG91_TEMPLATE_ID", ""),
		GoogleClientID:               getEnv("GOOGLE_CLIENT_ID", ""),
		TurnstileSecretKey:           getEnv("TURNSTILE_SECRET_KEY", ""),
		TurnstileBypass:              getEnv("TURNSTILE_TEST_BYPASS", "false") == "true",
		PaymentGateway:               getEnv("PAYMENT_GATEWAY", "razorpay"),
		StripeSecretKey:              getEnv("STRIPE_SECRET_KEY", ""),
		StripePublishableKey:         getEnv("STRIPE_PUBLISHABLE_KEY", ""),
		StripeWebhookSecret:          getEnv("STRIPE_WEBHOOK_SECRET", ""),
		RazorpayKeyID:                getEnv("RAZORPAY_KEY_ID", ""),
		RazorpaySecret:               getEnv("RAZORPAY_KEY_SECRET", ""),
		RazorpayWebhookSecret:        getEnv("RAZORPAY_WEBHOOK_SECRET", ""),
		CashfreeAppID:                getEnv("CASHFREE_APP_ID", ""),
		CashfreeSecret:               getEnv("CASHFREE_SECRET_KEY", ""),
		CashfreeEnv:                  getEnv("CASHFREE_ENV", "sandbox"),
		CashfreeReturnURL:            getEnv("CASHFREE_RETURN_URL", "https://yourstore.com/orders"),
		CheckoutEnabled:              checkoutEnabled,
		CheckoutEnabledSet:           checkoutEnabledSet,
		PartialPaymentEnabled:        getEnv("PARTIAL_PAYMENT_ENABLED", "true") == "true",
		PartialPaymentDefaultPercent: atoiDefault(getEnv("PARTIAL_PAYMENT_DEFAULT_PERCENT", "20"), 20),
		AllowFullCOD:                 getEnv("ALLOW_FULL_COD", "false") == "true",
		ShipmozoBaseURL:              getEnv("SHIPMOZO_BASE_URL", "https://shipping-api.com/app/api/v1"),
		ShipmozoPublicKey:            getEnv("SHIPMOZO_PUBLIC_KEY", ""),
		ShipmozoPrivateKey:           getEnv("SHIPMOZO_PRIVATE_KEY", ""),
		ShipmozoWarehouseID:          getEnv("SHIPMOZO_WAREHOUSE_ID", ""),
		ShippingWebhookToken:         getEnvWithFallback("SHIPPING_WEBHOOK_TOKEN", "SHIPROCKET_WEBHOOK_TOKEN", ""),
		WarehousePincode:             getEnv("WAREHOUSE_PINCODE", "110001"),
		ShiprocketToken:              getEnv("SHIPROCKET_TOKEN", ""),
		NotificationURL:              getEnv("NOTIFICATION_SERVICE_URL", "http://localhost:9090"),
		StorageProvider:              strings.ToLower(strings.TrimSpace(getEnv("STORAGE_PROVIDER", StorageProviderAWS))),
		S3Bucket:                     getEnv("S3_BUCKET", ""),
		S3Region:                     getEnv("S3_REGION", "ap-south-1"),
		S3PublicBaseURL:              getEnv("S3_PUBLIC_BASE_URL", ""),
		AWSAccessKeyID:               getEnv("AWS_ACCESS_KEY_ID", ""),
		AWSSecretAccessKey:           getEnv("AWS_SECRET_ACCESS_KEY", ""),
		AWSSessionToken:              getEnv("AWS_SESSION_TOKEN", ""),
		StorageBucket:                strings.TrimSpace(getEnv("STORAGE_BUCKET", "")),
		StorageEndpoint:              strings.TrimSpace(getEnv("STORAGE_ENDPOINT", "")),
		StorageRegion:                strings.TrimSpace(getEnv("STORAGE_REGION", "")),
		StorageAccessKeyID:           getEnv("STORAGE_ACCESS_KEY_ID", ""),
		StorageSecretAccessKey:       getEnv("STORAGE_SECRET_ACCESS_KEY", ""),
		StorageURLStyle:              strings.ToLower(strings.TrimSpace(getEnv("STORAGE_URL_STYLE", StorageURLStyleVirtual))),
		AdminEmail:                   getEnv("ADMIN_EMAIL", ""),
		AdminPassword:                getEnv("ADMIN_PASSWORD", ""),
		SMTPHost:                     getEnv("SMTP_HOST", ""),
		SMTPPort:                     getEnv("SMTP_PORT", "587"),
		SMTPUser:                     getEnv("SMTP_USER", ""),
		SMTPPass:                     getEnv("SMTP_PASS", ""),
		SMTPFrom:                     getEnv("SMTP_FROM", ""),
		SMTPFromName:                 getEnv("SMTP_FROM_NAME", ""),
		WhatsAppAccessToken:          getEnv("WHATSAPP_ACCESS_TOKEN", ""),
		WhatsAppPhoneNumberID:        getEnv("WHATSAPP_PHONE_NUMBER_ID", ""),
		WhatsAppTemplateLang:         getEnv("WHATSAPP_TEMPLATE_LANG", "en"),
		WhatsAppTplOrderConfirmed:    getEnv("WHATSAPP_TPL_ORDER_CONFIRMED", "order_confirmed"),
		WhatsAppTplOrderShipped:      getEnv("WHATSAPP_TPL_ORDER_SHIPPED", "order_shipped"),
		WhatsAppTplRefund:            getEnv("WHATSAPP_TPL_REFUND", "refund_processed"),
		StoreName:                    getEnv("STORE_NAME", "ElectroMart"),
		StoreURL:                     getEnv("STORE_URL", "https://electromart.in"),
		ContactNotifyEmail:           getEnv("CONTACT_NOTIFY_EMAIL", ""),
		BusinessGSTRegistered:        businessGSTRegistered,
		BusinessGSTRegisteredSet:     businessGSTRegisteredSet,
		BusinessGSTRegisteredValid:   businessGSTRegisteredValid,
		BusinessLegalName:            getEnv("BUSINESS_LEGAL_NAME", ""),
		BusinessAddress:              getEnv("BUSINESS_ADDRESS", ""),
		BusinessGSTIN:                getEnv("BUSINESS_GSTIN", ""),
		BusinessState:                getEnv("BUSINESS_STATE", ""),
		BusinessStateCode:            getEnv("BUSINESS_STATE_CODE", ""),
		DefaultGSTPercent:            atoiDefault(getEnv("DEFAULT_GST_PERCENT", "0"), 0),
		DefaultHSNCode:               getEnv("DEFAULT_HSN_CODE", ""),
		ShippingGSTPercent:           atoiDefault(getEnv("SHIPPING_GST_PERCENT", "0"), 0),
		ShippingHSNCode:              getEnv("SHIPPING_HSN_CODE", ""),
		ReturnWindowDays:             atoiDefault(getEnv("RETURN_WINDOW_DAYS", "7"), 7),
		PendingOrderTTLMinutes:       atoiDefault(getEnv("PENDING_ORDER_TTL_MINUTES", "30"), 30),
		GuestTokenSecret:             getEnvWithFallback("GUEST_TOKEN_SECRET", "JWT_SECRET", "dev-guest-secret"),
		OpsMonitorIntervalMinutes:    atoiDefault(getEnv("OPS_MONITOR_INTERVAL_MINUTES", "5"), 5),
		OpsShipmentStaleMinutes:      atoiDefault(getEnv("OPS_SHIPMENT_STALE_MINUTES", "120"), 120),
		OpsRefundStaleMinutes:        atoiDefault(getEnv("OPS_REFUND_STALE_MINUTES", "60"), 60),
		SentryMaxEventsPerHour:       atoiDefault(getEnv("SENTRY_MAX_EVENTS_PER_HOUR", "20"), 20),
		SentryDSN:                    getEnv("SENTRY_DSN", ""),
	}
}

func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

func getEnvWithFallback(primary, fallback, def string) string {
	if val := os.Getenv(primary); val != "" {
		return val
	}
	if val := os.Getenv(fallback); val != "" {
		return val
	}
	return def
}

func atoiDefault(s string, def int) int {
	n := 0
	for _, c := range s {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		} else {
			return def
		}
	}
	if n == 0 && s != "0" {
		return def
	}
	return n
}
