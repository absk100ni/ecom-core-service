package upload

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ecom-core-service/internal/config"

	"github.com/gin-gonic/gin"
)

// Expected URLs below were produced independently by botocore 1.34.162
// (S3SigV4QueryAuth) for the same credentials, hosts, paths and timestamp, so
// these tests do not compare the presigner against its own output.
const (
	goldenAccessKey = "AKIDEXAMPLE"
	goldenSecretKey = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"

	goldenRailwayVirtualPut = "https://catalog-abc123.t3.storageapi.dev/products/0a1b2c3d-work-light.jpg?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIDEXAMPLE%2F20261230%2Fauto%2Fs3%2Faws4_request&X-Amz-Date=20261230T120000Z&X-Amz-Expires=900&X-Amz-SignedHeaders=host&X-Amz-Signature=c0ab28e9e7a9675ec5a6a322576f01cdec8de588fabe2a712b7a0254463c238a"
	goldenRailwayPathGet    = "https://t3.storageapi.dev/catalog-abc123/products/0a1b2c3d-work-light.webp?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIDEXAMPLE%2F20261230%2Fauto%2Fs3%2Faws4_request&X-Amz-Date=20261230T120000Z&X-Amz-Expires=43200&X-Amz-SignedHeaders=host&X-Amz-Signature=f2064d0d5781153ffd613bd299e55c2899f3f7a738e241e8ee02a0b915ef38f2"
	goldenAWSVirtualPut     = "https://lucubraelec-assets.s3.ap-south-1.amazonaws.com/products/0a1b2c3d-.png?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIDEXAMPLE%2F20261230%2Fap-south-1%2Fs3%2Faws4_request&X-Amz-Date=20261230T120000Z&X-Amz-Expires=900&X-Amz-SignedHeaders=host&X-Amz-Security-Token=tok%2Fen%2Bx%3D&X-Amz-Signature=c91d5c71b4d898c1ed87e89b5c07d6ed1a416ad90bc5a91879439ff036ddef39"

	railwayMediaBase = "https://ecom-core-service-production.up.railway.app/api/v1/media"
)

var goldenTime = time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)

func railwayConfig(style string) *config.Config {
	return &config.Config{
		Environment: "production", Port: "8080", StorageProvider: config.StorageProviderRailway,
		StorageBucket: "catalog-abc123", StorageEndpoint: "https://t3.storageapi.dev", StorageRegion: "auto",
		StorageAccessKeyID: goldenAccessKey, StorageSecretAccessKey: goldenSecretKey, StorageURLStyle: style,
		S3PublicBaseURL: railwayMediaBase,
	}
}

func awsConfig() *config.Config {
	return &config.Config{
		Environment: "production", Port: "8080", StorageProvider: config.StorageProviderAWS,
		S3Bucket: "lucubraelec-assets", S3Region: "ap-south-1", S3PublicBaseURL: "https://d123example.cloudfront.net",
		AWSAccessKeyID: goldenAccessKey, AWSSecretAccessKey: goldenSecretKey, AWSSessionToken: "tok/en+x=",
	}
}

func mustStore(t *testing.T, cfg *config.Config) objectStore {
	t.Helper()
	store, configured, err := resolveStore(cfg)
	if err != nil || !configured {
		t.Fatalf("resolveStore configured=%v err=%v", configured, err)
	}
	return store
}

// assertSameSignedURL requires identical scheme, host, escaped path and every
// query value, including the signature. Query order is not significant to
// SigV4 because servers canonicalize it before verifying.
func assertSameSignedURL(t *testing.T, got, want string) {
	t.Helper()
	gotURL, gotErr := url.Parse(got)
	wantURL, wantErr := url.Parse(want)
	if gotErr != nil || wantErr != nil {
		t.Fatalf("unparseable URL: got=%v want=%v", gotErr, wantErr)
	}
	gotQuery, wantQuery := gotURL.Query(), wantURL.Query()
	if gotURL.Scheme != wantURL.Scheme || gotURL.Host != wantURL.Host || gotURL.EscapedPath() != wantURL.EscapedPath() || len(gotQuery) != len(wantQuery) {
		t.Fatalf("signed URL mismatch\n got: %s\nwant: %s", got, want)
	}
	for name, values := range wantQuery {
		if len(gotQuery[name]) != 1 || len(values) != 1 || gotQuery[name][0] != values[0] {
			t.Fatalf("query %s = %v, want %v\n got: %s\nwant: %s", name, gotQuery[name], values, got, want)
		}
	}
}

func TestSignedURLsMatchIndependentBotocoreSignatures(t *testing.T) {
	cases := []struct {
		name   string
		cfg    *config.Config
		method string
		key    string
		ttl    time.Duration
		want   string
	}{
		{"railway virtual-hosted upload", railwayConfig(config.StorageURLStyleVirtual), http.MethodPut, "products/0a1b2c3d-work-light.jpg", uploadURLTTL, goldenRailwayVirtualPut},
		{"railway path-style download", railwayConfig(config.StorageURLStylePath), http.MethodGet, "products/0a1b2c3d-work-light.webp", mediaURLTTL, goldenRailwayPathGet},
		{"aws virtual-hosted upload with session token", awsConfig(), http.MethodPut, "products/0a1b2c3d-.png", uploadURLTTL, goldenAWSVirtualPut},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertSameSignedURL(t, mustStore(t, tc.cfg).signedURL(tc.method, tc.key, tc.ttl, goldenTime), tc.want)
		})
	}
}

func TestPublicURLUsesProviderBase(t *testing.T) {
	key := "products/0a1b2c3d-work-light.jpg"
	if got := mustStore(t, railwayConfig(config.StorageURLStyleVirtual)).publicURL(key); got != railwayMediaBase+"/"+key {
		t.Fatalf("railway public URL = %s", got)
	}
	cfg := railwayConfig(config.StorageURLStyleVirtual)
	cfg.S3PublicBaseURL = railwayMediaBase + "/"
	if got := mustStore(t, cfg).publicURL(key); got != railwayMediaBase+"/"+key {
		t.Fatalf("trailing slash was not normalized: %s", got)
	}
	if got := mustStore(t, awsConfig()).publicURL(key); got != "https://d123example.cloudfront.net/"+key {
		t.Fatalf("aws public URL = %s", got)
	}
}

func TestResolveStoreRejectsInvalidRailwayConfiguration(t *testing.T) {
	cases := map[string]struct {
		mutate func(*config.Config)
		want   error
	}{
		"http endpoint":          {func(c *config.Config) { c.StorageEndpoint = "http://t3.storageapi.dev" }, errStorageInvalid},
		"endpoint with path":     {func(c *config.Config) { c.StorageEndpoint = "https://t3.storageapi.dev/bucket" }, errStorageInvalid},
		"endpoint with query":    {func(c *config.Config) { c.StorageEndpoint = "https://t3.storageapi.dev?x=1" }, errStorageInvalid},
		"endpoint credentials":   {func(c *config.Config) { c.StorageEndpoint = "https://u:p@t3.storageapi.dev" }, errStorageInvalid},
		"unknown url style":      {func(c *config.Config) { c.StorageURLStyle = "auto" }, errStorageInvalid},
		"uppercase bucket":       {func(c *config.Config) { c.StorageBucket = "Catalog" }, errStorageInvalid},
		"bucket with slash":      {func(c *config.Config) { c.StorageBucket = "catalog/evil" }, errStorageInvalid},
		"missing region":         {func(c *config.Config) { c.StorageRegion = "" }, errStorageInvalid},
		"missing public base":    {func(c *config.Config) { c.S3PublicBaseURL = "" }, errRailwayBaseInvalid},
		"cdn public base":        {func(c *config.Config) { c.S3PublicBaseURL = "https://d123example.cloudfront.net" }, errRailwayBaseInvalid},
		"http public base":       {func(c *config.Config) { c.S3PublicBaseURL = "http://api.example.com/api/v1/media" }, errRailwayBaseInvalid},
		"missing access key":     {func(c *config.Config) { c.StorageAccessKeyID = "" }, errCredentialsMissing},
		"missing secret key":     {func(c *config.Config) { c.StorageSecretAccessKey = "" }, errCredentialsMissing},
		"unknown provider":       {func(c *config.Config) { c.StorageProvider = "gcs" }, errProviderInvalid},
		"empty provider literal": {func(c *config.Config) { c.StorageProvider = "" }, errProviderInvalid},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := railwayConfig(config.StorageURLStyleVirtual)
			tc.mutate(cfg)
			if _, _, err := resolveStore(cfg); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestResolveStoreAWSRules(t *testing.T) {
	cfg := awsConfig()
	cfg.S3PublicBaseURL = ""
	if _, _, err := resolveStore(cfg); !errors.Is(err, errPublicBaseMissing) {
		t.Fatalf("production aws without base: err = %v", err)
	}
	cfg.Environment = "development"
	store, configured, err := resolveStore(cfg)
	if err != nil || !configured || store.publicURL("products/x.jpg") != "https://lucubraelec-assets.s3.ap-south-1.amazonaws.com/products/x.jpg" {
		t.Fatalf("development aws fallback: configured=%v err=%v url=%s", configured, err, store.publicURL("products/x.jpg"))
	}
	cfg = awsConfig()
	cfg.AWSSecretAccessKey = ""
	if _, _, err := resolveStore(cfg); !errors.Is(err, errCredentialsMissing) {
		t.Fatalf("aws without secret: err = %v", err)
	}
}

func TestResolveStoreReportsUnconfiguredWhenBucketMissing(t *testing.T) {
	for name, cfg := range map[string]*config.Config{"aws": awsConfig(), "railway": railwayConfig(config.StorageURLStyleVirtual)} {
		cfg.S3Bucket, cfg.StorageBucket = "", ""
		if _, configured, err := resolveStore(cfg); configured || err != nil {
			t.Fatalf("%s without bucket: configured=%v err=%v", name, configured, err)
		}
	}
}

func TestRailwayDevelopmentDefaultsMediaBaseToLocalBackend(t *testing.T) {
	cfg := railwayConfig(config.StorageURLStyleVirtual)
	cfg.Environment = "development"
	cfg.S3PublicBaseURL = ""
	if got := mustStore(t, cfg).publicURL("products/x.jpg"); got != "http://localhost:8080/api/v1/media/products/x.jpg" {
		t.Fatalf("development railway public URL = %s", got)
	}
}

func presign(t *testing.T, cfg *config.Config, filename, contentType string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	body, _ := json.Marshal(map[string]string{"filename": filename, "content_type": contentType})
	ctx.Request = httptest.NewRequest(http.MethodPost, "/admin/uploads/presign", strings.NewReader(string(body)))
	ctx.Request.Header.Set("Content-Type", "application/json")
	NewHandler(cfg).PresignedURL(ctx)
	result := map[string]string{}
	_ = json.Unmarshal(recorder.Body.Bytes(), &result)
	return recorder, result
}

func TestRailwayPresignReturnsBucketUploadAndServableMediaURL(t *testing.T) {
	cases := []struct{ style, host, pathPrefix string }{
		{config.StorageURLStyleVirtual, "catalog-abc123.t3.storageapi.dev", ""},
		{config.StorageURLStylePath, "t3.storageapi.dev", "/catalog-abc123"},
	}
	filenames := map[string]string{"Work Light 20W!!.JPG": "image/jpeg", "!!!.png": "image/png", "हिंदी.webp": "image/webp"}
	for _, tc := range cases {
		for filename, contentType := range filenames {
			recorder, body := presign(t, railwayConfig(tc.style), filename, contentType)
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s %q: status %d body %s", tc.style, filename, recorder.Code, recorder.Body.String())
			}
			key := body["key"]
			if !mediaKeyPattern.MatchString(key) {
				t.Fatalf("generated key %q is not servable by the media route", key)
			}
			if body["public_url"] != railwayMediaBase+"/"+key {
				t.Fatalf("public_url = %s, want %s/%s", body["public_url"], railwayMediaBase, key)
			}
			upload, err := url.Parse(body["upload_url"])
			if err != nil {
				t.Fatal(err)
			}
			query := upload.Query()
			if upload.Scheme != "https" || upload.Host != tc.host || upload.Path != tc.pathPrefix+"/"+key ||
				query.Get("X-Amz-Expires") != "900" || query.Get("X-Amz-SignedHeaders") != "host" ||
				!strings.HasPrefix(query.Get("X-Amz-Credential"), goldenAccessKey+"/") || !strings.HasSuffix(query.Get("X-Amz-Credential"), "/auto/s3/aws4_request") ||
				len(query.Get("X-Amz-Signature")) != 64 {
				t.Fatalf("%s upload URL is not a valid Railway presigned PUT: %s", tc.style, body["upload_url"])
			}
			if strings.Contains(recorder.Body.String(), goldenSecretKey) {
				t.Fatal("presign response leaked the secret key")
			}
		}
	}
}

func TestPresignFailsClosedForMisconfiguredRailway(t *testing.T) {
	cfg := railwayConfig(config.StorageURLStyleVirtual)
	cfg.S3PublicBaseURL = "https://d123example.cloudfront.net"
	recorder, body := presign(t, cfg, "light.jpg", "image/jpeg")
	if recorder.Code != http.StatusServiceUnavailable || body["upload_url"] != "" || !strings.Contains(body["error"], config.MediaRoutePath) {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cfg = railwayConfig(config.StorageURLStyleVirtual)
	cfg.StorageBucket = ""
	recorder, body = presign(t, cfg, "light.jpg", "image/jpeg")
	if recorder.Code != http.StatusServiceUnavailable || body["mock"] != "" {
		t.Fatalf("production without bucket must not fall back to local uploads: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func mediaRouter(handler *Handler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/v1/media/*key", handler.Media)
	router.HEAD("/api/v1/media/*key", handler.Media)
	return router
}

func handlerAt(cfg *config.Config, now time.Time) *Handler {
	handler := NewHandler(cfg)
	handler.now = func() time.Time { return now }
	return handler
}

func TestMediaRedirectsToIndependentlyVerifiedSignedURL(t *testing.T) {
	now := goldenTime.Add(150 * time.Minute) // 14:30 UTC, inside the 12:00-18:00 window
	router := mediaRouter(handlerAt(railwayConfig(config.StorageURLStylePath), now))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(method, "/api/v1/media/products/0a1b2c3d-work-light.webp", nil))
		if recorder.Code != http.StatusFound {
			t.Fatalf("%s status = %d body=%s", method, recorder.Code, recorder.Body.String())
		}
		assertSameSignedURL(t, recorder.Header().Get("Location"), goldenRailwayPathGet)
		if cache := recorder.Header().Get("Cache-Control"); cache != "public, max-age=12600" {
			t.Fatalf("%s Cache-Control = %q, want remaining window 12600s", method, cache)
		}
		if recorder.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s missing nosniff", method)
		}
	}
}

func TestMediaRedirectIsStableWithinWindowAndRotatesAfter(t *testing.T) {
	location := func(now time.Time) string {
		recorder := httptest.NewRecorder()
		mediaRouter(handlerAt(railwayConfig(config.StorageURLStyleVirtual), now)).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/media/products/0a1b2c3d-work-light.jpg", nil))
		return recorder.Header().Get("Location")
	}
	first, later := location(goldenTime.Add(time.Minute)), location(goldenTime.Add(5*time.Hour))
	if first == "" || first != later {
		t.Fatalf("signed URL changed inside one window:\n%s\n%s", first, later)
	}
	if next := location(goldenTime.Add(6 * time.Hour)); next == first || !strings.Contains(next, "X-Amz-Date=20261230T180000Z") {
		t.Fatalf("signed URL did not rotate at the window boundary: %s", next)
	}
}

func TestMediaCacheNeverOutlivesSignedURL(t *testing.T) {
	now := goldenTime.Add(6*time.Hour - 30*time.Second) // 17:59:30
	recorder := httptest.NewRecorder()
	mediaRouter(handlerAt(railwayConfig(config.StorageURLStyleVirtual), now)).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/media/products/0a1b2c3d-work-light.jpg", nil))
	if cache := recorder.Header().Get("Cache-Control"); cache != "public, max-age=60" {
		t.Fatalf("Cache-Control = %q, want floor of 60s", cache)
	}
	signed, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	signedAt, _ := time.Parse("20060102T150405Z", signed.Query().Get("X-Amz-Date"))
	if expiry := signedAt.Add(12 * time.Hour); !expiry.After(now.Add(time.Minute)) || signed.Query().Get("X-Amz-Expires") != "43200" {
		t.Fatalf("cached redirect could outlive its signature: signedAt=%s expires=%s", signedAt, signed.Query().Get("X-Amz-Expires"))
	}
}

func TestMediaRejectsKeysOutsideProductImages(t *testing.T) {
	router := mediaRouter(handlerAt(railwayConfig(config.StorageURLStyleVirtual), goldenTime))
	paths := []string{
		"/api/v1/media/",
		"/api/v1/media/products/",
		"/api/v1/media/products/.jpg",
		"/api/v1/media/products/../admins.jpg",
		"/api/v1/media/products/%2e%2e/secret.jpg",
		"/api/v1/media/products/a%2Fb.jpg",
		"/api/v1/media/products/a.svg",
		"/api/v1/media/products/a.html",
		"/api/v1/media/products/a.jpeg",
		"/api/v1/media/products/A.jpg",
		"/api/v1/media/products/a.jpg/extra",
		"/api/v1/media/products/a.jpg%00.png",
		"/api/v1/media/other/a.jpg",
		"/api/v1/media/backups/db.jpg",
	}
	for _, path := range paths {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound || recorder.Header().Get("Location") != "" {
			t.Fatalf("%s: status=%d location=%q", path, recorder.Code, recorder.Header().Get("Location"))
		}
	}
}

func TestMediaUnavailableUnlessRailwayIsSelectedAndConfigured(t *testing.T) {
	path := "/api/v1/media/products/0a1b2c3d-work-light.jpg"
	serve := func(cfg *config.Config) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		mediaRouter(handlerAt(cfg, goldenTime)).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}
	if recorder := serve(awsConfig()); recorder.Code != http.StatusNotFound {
		t.Fatalf("aws provider must not expose media redirects: %d", recorder.Code)
	}
	missingSecret := railwayConfig(config.StorageURLStyleVirtual)
	missingSecret.StorageSecretAccessKey = ""
	noBucket := railwayConfig(config.StorageURLStyleVirtual)
	noBucket.StorageBucket = ""
	for name, cfg := range map[string]*config.Config{"missing secret": missingSecret, "missing bucket": noBucket} {
		recorder := serve(cfg)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Location") != "" || strings.Contains(recorder.Body.String(), "STORAGE_") {
			t.Fatalf("%s: status=%d body=%s", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestDirectUploadNeverWritesLocallyWhenBucketStorageIsSelected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, cfg := range map[string]*config.Config{"railway": railwayConfig(config.StorageURLStyleVirtual), "aws": awsConfig()} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		body := &strings.Builder{}
		boundary := "test-boundary"
		body.WriteString("--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"light.jpg\"\r\nContent-Type: image/jpeg\r\n\r\nimage\r\n--" + boundary + "--\r\n")
		ctx.Request = httptest.NewRequest(http.MethodPost, "/admin/upload/image", strings.NewReader(body.String()))
		ctx.Request.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
		before, _ := filepath.Glob("/tmp/ecom-uploads/products/*")
		NewHandler(cfg).DirectUpload(ctx)
		after, _ := filepath.Glob("/tmp/ecom-uploads/products/*")
		if recorder.Code != http.StatusNotImplemented || len(after) != len(before) {
			t.Fatalf("%s: status=%d files before=%d after=%d", name, recorder.Code, len(before), len(after))
		}
	}
}
