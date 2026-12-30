package config

import "testing"

func TestLoadParsesExplicitGSTRegistrationMode(t *testing.T) {
	t.Setenv("BUSINESS_GST_REGISTERED", "false")
	cfg := Load()
	if cfg.BusinessGSTRegistered || !cfg.BusinessGSTRegisteredSet || !cfg.BusinessGSTRegisteredValid {
		t.Fatalf("false mode was not parsed explicitly: %+v", cfg)
	}

	t.Setenv("BUSINESS_GST_REGISTERED", "yes")
	cfg = Load()
	if !cfg.BusinessGSTRegisteredSet || cfg.BusinessGSTRegisteredValid {
		t.Fatal("invalid registration mode must be rejected by production validation")
	}
}

func TestValidateProductionAllowsDevelopment(t *testing.T) {
	if err := ValidateProduction(&Config{Environment: "development"}); err != nil {
		t.Fatalf("development should not require production integrations: %v", err)
	}
}

func TestValidateProductionRejectsUnknownEnvironment(t *testing.T) {
	if err := ValidateProduction(&Config{Environment: "prod"}); err == nil {
		t.Fatal("unknown environment must not bypass production validation")
	}
}

func TestValidateProductionRejectsUnsafeConfiguration(t *testing.T) {
	cfg := &Config{Environment: "production", PaymentGateway: "razorpay", CORSOrigins: "*", JWTSecret: "dev-secret-key", GuestTokenSecret: "dev-guest-secret"}
	if err := ValidateProduction(cfg); err == nil {
		t.Fatal("expected unsafe production configuration to fail")
	}
}

func TestValidateProductionRejectsSharedGuestSecretAndUnsupportedGateway(t *testing.T) {
	cfg := &Config{
		Environment: "production", BindHost: "0.0.0.0", BindHostSet: true, CheckoutEnabledSet: true,
		JWTSecret: "same-secret", GuestTokenSecret: "same-secret", GoogleClientID: "google", CORSOrigins: "https://lucubraelec.in",
		PaymentGateway: "stripe", StripeSecretKey: "set", StripePublishableKey: "set", StripeWebhookSecret: "set",
		ShipmozoPublicKey: "set", ShipmozoPrivateKey: "set", ShipmozoWarehouseID: "set",
		StorageProvider: StorageProviderAWS, S3Bucket: "assets", S3Region: "ap-south-1", S3PublicBaseURL: "https://assets.example.com",
		AWSAccessKeyID: "configured", AWSSecretAccessKey: "configured",
		BusinessGSTRegistered: true, BusinessGSTRegisteredSet: true, BusinessGSTRegisteredValid: true,
		BusinessLegalName: "Business", BusinessAddress: "Address", BusinessGSTIN: "06ABCDE1234F1Z5", BusinessState: "Haryana", BusinessStateCode: "06",
		ShippingGSTPercent: 18, ShippingHSNCode: "996812", StoreName: "LucubraElec", StoreURL: "https://lucubraelec.in",
	}
	if err := ValidateProduction(cfg); err == nil {
		t.Fatal("expected shared guest secret and unsupported launch gateway to fail")
	}
}

func TestValidateProductionAcceptsExplicitNonGSTConfiguration(t *testing.T) {
	cfg := &Config{
		Environment: "production", BindHost: "0.0.0.0", BindHostSet: true, CheckoutEnabled: false, CheckoutEnabledSet: true,
		JWTSecret: "jwt-secret-32-characters-minimum-123", GuestTokenSecret: "guest-secret-32-characters-minimum", GoogleClientID: "google-client", CORSOrigins: "https://lucubraelec.in",
		PartialPaymentEnabled: true, PartialPaymentDefaultPercent: 20, AllowFullCOD: false,
		PaymentGateway: "razorpay", RazorpayKeyID: "configured", RazorpaySecret: "configured", RazorpayWebhookSecret: "configured",
		ShipmozoPublicKey: "configured", ShipmozoPrivateKey: "configured", ShipmozoWarehouseID: "configured",
		StorageProvider: StorageProviderAWS, S3Bucket: "assets", S3Region: "ap-south-1", S3PublicBaseURL: "https://assets.example.com",
		AWSAccessKeyID: "configured", AWSSecretAccessKey: "configured",
		BusinessGSTRegistered: false, BusinessGSTRegisteredSet: true, BusinessGSTRegisteredValid: true,
		BusinessLegalName: "Business", BusinessAddress: "Address", BusinessState: "Maharashtra",
		StoreName: "LucubraElec", StoreURL: "https://lucubraelec.in",
	}
	if err := ValidateProduction(cfg); err != nil {
		t.Fatalf("explicit non-GST configuration should pass without GSTIN or HSN: %v", err)
	}
}

func TestValidateProductionAcceptsRailwayStorageAndRejectsMissingMediaBase(t *testing.T) {
	cfg := &Config{
		Environment: "production", BindHost: "0.0.0.0", BindHostSet: true, CheckoutEnabled: false, CheckoutEnabledSet: true,
		JWTSecret: "jwt-secret-32-characters-minimum-123", GuestTokenSecret: "guest-secret-32-characters-minimum", GoogleClientID: "google-client", CORSOrigins: "https://lucubraelec.in",
		PartialPaymentEnabled: true, PartialPaymentDefaultPercent: 20, AllowFullCOD: false,
		PaymentGateway: "razorpay", RazorpayKeyID: "configured", RazorpaySecret: "configured", RazorpayWebhookSecret: "configured",
		ShipmozoPublicKey: "configured", ShipmozoPrivateKey: "configured", ShipmozoWarehouseID: "configured",
		StorageProvider: StorageProviderRailway, StorageBucket: "catalog-abc123", StorageEndpoint: "https://t3.storageapi.dev",
		StorageRegion: "auto", StorageAccessKeyID: "configured", StorageSecretAccessKey: "configured", StorageURLStyle: StorageURLStyleVirtual,
		S3PublicBaseURL:       "https://ecom-core-service-production.up.railway.app/api/v1/media",
		BusinessGSTRegistered: false, BusinessGSTRegisteredSet: true, BusinessGSTRegisteredValid: true,
		BusinessLegalName: "Business", BusinessAddress: "Address", BusinessState: "Haryana",
		StoreName: "LucubraElec", StoreURL: "https://lucubraelec.in",
	}
	if err := ValidateProduction(cfg); err != nil {
		t.Fatalf("complete railway storage configuration should pass: %v", err)
	}
	cfg.S3PublicBaseURL = ""
	if err := ValidateProduction(cfg); err == nil || err.Error() != "unsafe production configuration: storage" {
		t.Fatalf("missing railway media base must fail only storage, got %v", err)
	}
}

func TestValidateProductionAcceptsCompleteConfiguration(t *testing.T) {
	cfg := &Config{
		Environment: "production", BindHost: "0.0.0.0", BindHostSet: true, CheckoutEnabled: false, CheckoutEnabledSet: true,
		JWTSecret: "jwt-secret-32-characters-minimum-123", GuestTokenSecret: "guest-secret-32-characters-minimum", GoogleClientID: "google-client", CORSOrigins: "https://lucubraelec.in",
		PartialPaymentEnabled: true, PartialPaymentDefaultPercent: 20, AllowFullCOD: false,
		PaymentGateway: "razorpay", RazorpayKeyID: "configured", RazorpaySecret: "configured", RazorpayWebhookSecret: "configured",
		ShipmozoPublicKey: "configured", ShipmozoPrivateKey: "configured", ShipmozoWarehouseID: "configured", ShippingWebhookToken: "configured",
		StorageProvider: StorageProviderAWS, S3Bucket: "assets", S3Region: "ap-south-1", S3PublicBaseURL: "https://assets.example.com",
		AWSAccessKeyID: "configured", AWSSecretAccessKey: "configured",
		BusinessGSTRegistered: true, BusinessGSTRegisteredSet: true, BusinessGSTRegisteredValid: true,
		BusinessLegalName: "Business", BusinessAddress: "Address", BusinessGSTIN: "06ABCDE1234F1Z5", BusinessState: "Haryana", BusinessStateCode: "06",
		ShippingGSTPercent: 18, ShippingHSNCode: "996812", StoreName: "LucubraElec", StoreURL: "https://lucubraelec.in",
	}
	if err := ValidateProduction(cfg); err != nil {
		t.Fatalf("complete configuration should pass: %v", err)
	}
}
