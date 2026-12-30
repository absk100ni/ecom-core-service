package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type recordingLimiter struct{ keys []string }

func (r *recordingLimiter) RateAllow(_ context.Context, key string, _ int, _ time.Duration) (bool, bool) {
	r.keys = append(r.keys, key)
	return true, true
}

func TestRateLimitPoliciesUseSeparateRedisKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	limiter := &recordingLimiter{}
	router := gin.New()
	router.Use(RateLimitMiddleware(limiter, 60, time.Minute))
	router.POST("/guest/orders", RateLimitMiddleware(limiter, 3, 10*time.Minute), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/guest/orders", nil))
	if len(limiter.keys) != 2 {
		t.Fatalf("recorded keys = %v, want two policies", limiter.keys)
	}
	if limiter.keys[0] == limiter.keys[1] {
		t.Fatalf("rate-limit policies collided on key %q", limiter.keys[0])
	}
}

func TestLocalFallbackKeepsRoutesIndependent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RateLimitMiddleware(nil, 1, time.Minute))
	router.GET("/a", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.GET("/b", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, path := range []string{"/a", "/b"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNoContent {
			t.Fatalf("first request to %s returned %d", path, response.Code)
		}
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/a", nil))
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("second request to same route returned %d, want 429", response.Code)
	}
	if response.Header().Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", response.Header().Get("Retry-After"))
	}
	body := response.Body.String()
	if strings.Contains(strings.ToLower(body), "rate limit") || !strings.Contains(body, "retry_after_seconds") {
		t.Fatalf("rate-limit response is not customer-friendly: %s", body)
	}
}

func TestCriticalRouteBypassesGlobalLimiter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	limiter := &recordingLimiter{}
	router := gin.New()
	router.Use(RateLimitMiddlewareExcept(limiter, 60, time.Minute, "/api/v1/payment/webhook"))
	router.POST("/api/v1/payment/webhook", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhook", nil))
	if len(limiter.keys) != 0 {
		t.Fatalf("webhook unexpectedly consumed rate limit: %v", limiter.keys)
	}
}

func TestPrefixExemptionCoversOnlyPathsUnderPrefix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	limiter := &recordingLimiter{}
	router := gin.New()
	router.Use(RateLimitMiddlewareExcept(limiter, 60, time.Minute, "/api/v1/media/"))
	ok := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	router.GET("/api/v1/media/*key", ok)
	router.GET("/api/v1/mediax", ok)
	router.GET("/api/v1/products", ok)
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/media/products/a.jpg", nil))
	if len(limiter.keys) != 0 {
		t.Fatalf("media path consumed the global limit: %v", limiter.keys)
	}
	for _, path := range []string{"/api/v1/mediax", "/api/v1/products"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if len(limiter.keys) != 2 {
		t.Fatalf("non-media paths must stay rate limited, recorded %v", limiter.keys)
	}
}

func TestMaxRequestBodyBytesRejectsOversizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(MaxRequestBodyBytes(4))
	router.POST("/", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("12345"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusRequestEntityTooLarge)
	}
}
