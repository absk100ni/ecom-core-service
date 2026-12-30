package config

import (
	"strings"
	"testing"
)

func completeAWSStorage() *Config {
	return &Config{
		StorageProvider: StorageProviderAWS, S3Bucket: "lucubraelec-assets", S3Region: "ap-south-1",
		S3PublicBaseURL: "https://d123example.cloudfront.net", AWSAccessKeyID: "AKIDEXAMPLE", AWSSecretAccessKey: "secret",
	}
}

func completeRailwayStorage() *Config {
	return &Config{
		StorageProvider: StorageProviderRailway, StorageBucket: "catalog-abc123", StorageEndpoint: "https://t3.storageapi.dev",
		StorageRegion: "auto", StorageAccessKeyID: "AKIDEXAMPLE", StorageSecretAccessKey: "secret", StorageURLStyle: StorageURLStyleVirtual,
		S3PublicBaseURL: "https://ecom-core-service-production.up.railway.app/api/v1/media",
	}
}

func TestStorageCheckAcceptsCompleteProviders(t *testing.T) {
	for name, cfg := range map[string]*Config{"aws": completeAWSStorage(), "railway": completeRailwayStorage()} {
		if ready, detail := StorageCheck(cfg); !ready {
			t.Fatalf("%s storage should be ready: %s", name, detail)
		}
	}
	pathStyle := completeRailwayStorage()
	pathStyle.StorageURLStyle = StorageURLStylePath
	pathStyle.S3PublicBaseURL += "/"
	if ready, detail := StorageCheck(pathStyle); !ready {
		t.Fatalf("path-style railway storage with trailing slash should be ready: %s", detail)
	}
}

func TestStorageCheckRejectsEachIncompleteAWSField(t *testing.T) {
	mutations := map[string]func(*Config){
		"bucket":         func(c *Config) { c.S3Bucket = "" },
		"region":         func(c *Config) { c.S3Region = "" },
		"public base":    func(c *Config) { c.S3PublicBaseURL = "" },
		"http base":      func(c *Config) { c.S3PublicBaseURL = "http://d123example.cloudfront.net" },
		"base query":     func(c *Config) { c.S3PublicBaseURL = "https://d123example.cloudfront.net?x=1" },
		"access key":     func(c *Config) { c.AWSAccessKeyID = "" },
		"secret key":     func(c *Config) { c.AWSSecretAccessKey = "" },
		"railway fields": func(c *Config) { c.StorageProvider = StorageProviderRailway },
	}
	for name, mutate := range mutations {
		cfg := completeAWSStorage()
		mutate(cfg)
		if ready, _ := StorageCheck(cfg); ready {
			t.Fatalf("aws storage with invalid %s must not be ready", name)
		}
	}
}

func TestStorageCheckRejectsEachIncompleteRailwayField(t *testing.T) {
	mutations := map[string]func(*Config){
		"bucket":               func(c *Config) { c.StorageBucket = "" },
		"region":               func(c *Config) { c.StorageRegion = "" },
		"access key":           func(c *Config) { c.StorageAccessKeyID = "" },
		"secret key":           func(c *Config) { c.StorageSecretAccessKey = "" },
		"endpoint":             func(c *Config) { c.StorageEndpoint = "" },
		"http endpoint":        func(c *Config) { c.StorageEndpoint = "http://t3.storageapi.dev" },
		"endpoint path":        func(c *Config) { c.StorageEndpoint = "https://t3.storageapi.dev/catalog-abc123" },
		"endpoint credentials": func(c *Config) { c.StorageEndpoint = "https://user:pass@t3.storageapi.dev" },
		"url style":            func(c *Config) { c.StorageURLStyle = "auto" },
		"public base missing":  func(c *Config) { c.S3PublicBaseURL = "" },
		"public base http":     func(c *Config) { c.S3PublicBaseURL = "http://ecom-core-service-production.up.railway.app/api/v1/media" },
		"public base cdn":      func(c *Config) { c.S3PublicBaseURL = "https://d123example.cloudfront.net" },
		"public base subpath":  func(c *Config) { c.S3PublicBaseURL = "https://api.example.com/api/v1/media/products" },
		"public base query":    func(c *Config) { c.S3PublicBaseURL = "https://api.example.com/api/v1/media?x=1" },
		"aws provider":         func(c *Config) { c.StorageProvider = StorageProviderAWS },
	}
	for name, mutate := range mutations {
		cfg := completeRailwayStorage()
		mutate(cfg)
		if ready, _ := StorageCheck(cfg); ready {
			t.Fatalf("railway storage with invalid %s must not be ready", name)
		}
	}
}

func TestStorageCheckRejectsUnknownProvider(t *testing.T) {
	for _, provider := range []string{"", "gcs", "Railway"} {
		cfg := completeRailwayStorage()
		cfg.StorageProvider = provider
		ready, detail := StorageCheck(cfg)
		if ready || !strings.Contains(detail, "aws or railway") {
			t.Fatalf("provider %q: ready=%v detail=%q", provider, ready, detail)
		}
	}
}

func TestLoadNormalizesStorageSelection(t *testing.T) {
	t.Setenv("STORAGE_PROVIDER", "  Railway ")
	t.Setenv("STORAGE_URL_STYLE", " PATH ")
	t.Setenv("STORAGE_BUCKET", " catalog-abc123 ")
	t.Setenv("STORAGE_ENDPOINT", " https://t3.storageapi.dev ")
	cfg := Load()
	if cfg.StorageProvider != StorageProviderRailway || cfg.StorageURLStyle != StorageURLStylePath ||
		cfg.StorageBucket != "catalog-abc123" || cfg.StorageEndpoint != "https://t3.storageapi.dev" {
		t.Fatalf("storage selection not normalized: provider=%q style=%q bucket=%q endpoint=%q", cfg.StorageProvider, cfg.StorageURLStyle, cfg.StorageBucket, cfg.StorageEndpoint)
	}
}

func TestLoadDefaultsStorageToAWSVirtualHosting(t *testing.T) {
	t.Setenv("STORAGE_PROVIDER", "")
	t.Setenv("STORAGE_URL_STYLE", "")
	cfg := Load()
	if cfg.StorageProvider != StorageProviderAWS || cfg.StorageURLStyle != StorageURLStyleVirtual {
		t.Fatalf("defaults = provider %q style %q, want aws/virtual", cfg.StorageProvider, cfg.StorageURLStyle)
	}
}
