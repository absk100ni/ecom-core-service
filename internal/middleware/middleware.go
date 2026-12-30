package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ecom-core-service/pkg/logger"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

var log = logger.New("MIDDLEWARE", "AUTH")

type Claims struct {
	UserID  string `json:"user_id"`
	Phone   string `json:"phone"`
	IsAdmin bool   `json:"is_admin"`
	jwt.RegisteredClaims
}

func GenerateToken(userID, phone, secret string, isAdmin bool) (string, error) {
	claims := Claims{
		UserID: userID, Phone: phone, IsAdmin: isAdmin,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(72 * time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}

func AuthMiddleware(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Authorization required"})
			return
		}
		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		if tokenStr == authHeader {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid token format"})
			return
		}
		claims := &Claims{}
		token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (interface{}, error) {
			return []byte(secret), nil
		}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
		if err != nil || !token.Valid {
			log.Warn("AuthMiddleware", "Invalid or expired token", "ip", c.ClientIP())
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid or expired token"})
			return
		}
		c.Set("user_id", claims.UserID)
		c.Set("phone", claims.Phone)
		c.Set("is_admin", claims.IsAdmin)
		c.Next()
	}
}

func AdminMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		isAdmin, exists := c.Get("is_admin")
		if !exists || !isAdmin.(bool) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Admin access required"})
			return
		}
		c.Next()
	}
}

// rateLimiter is the subset of pkg/cache.Cache the middleware needs. Declaring it as an
// interface here keeps the middleware package free of a direct cache/redis dependency and
// makes the limiter trivially testable.
type rateLimiter interface {
	RateAllow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, counted bool)
}

// RateLimitMiddleware limits requests per client IP to maxReq per window.
func RateLimitMiddleware(shared rateLimiter, maxReq int, window time.Duration) gin.HandlerFunc {
	return rateLimitMiddleware(shared, maxReq, window, nil)
}

// RateLimitMiddlewareExcept applies the same limiter while exempting paths that
// must never be dropped by customer traffic, such as payment webhooks and health
// probes. An entry ending in "/" exempts every path under that prefix; such
// routes are expected to attach their own dedicated limiter.
func RateLimitMiddlewareExcept(shared rateLimiter, maxReq int, window time.Duration, excludedPaths ...string) gin.HandlerFunc {
	excluded := make(map[string]struct{}, len(excludedPaths))
	prefixes := make([]string, 0)
	for _, path := range excludedPaths {
		if strings.HasSuffix(path, "/") {
			prefixes = append(prefixes, path)
			continue
		}
		excluded[path] = struct{}{}
	}
	return rateLimitMiddleware(shared, maxReq, window, excluded, prefixes...)
}

func rateLimitMiddleware(shared rateLimiter, maxReq int, window time.Duration, excluded map[string]struct{}, excludedPrefixes ...string) gin.HandlerFunc {
	type client struct {
		limiter  *rate.Limiter
		lastSeen time.Time
	}
	var mu sync.Mutex
	clients := make(map[string]*client)
	go func() {
		for {
			time.Sleep(time.Minute)
			mu.Lock()
			for ip, c := range clients {
				if time.Since(c.lastSeen) > 3*time.Minute {
					delete(clients, ip)
				}
			}
			mu.Unlock()
		}
	}()

	localAllow := func(key string) bool {
		mu.Lock()
		if _, ok := clients[key]; !ok {
			clients[key] = &client{limiter: rate.NewLimiter(rate.Every(window/time.Duration(maxReq)), maxReq)}
		}
		clients[key].lastSeen = time.Now()
		l := clients[key].limiter
		mu.Unlock()
		return l.Allow()
	}

	return func(c *gin.Context) {
		if _, skip := excluded[c.Request.URL.Path]; skip {
			c.Next()
			return
		}
		for _, prefix := range excludedPrefixes {
			if strings.HasPrefix(c.Request.URL.Path, prefix) {
				c.Next()
				return
			}
		}
		ip := c.ClientIP()
		route := c.FullPath()
		if route == "" {
			route = c.Request.URL.Path
		}
		// Every policy gets a distinct Redis namespace. Reusing ratelimit:<ip>
		// caused the global browsing counter to consume guest checkout's much
		// smaller allowance and made each policy inherit another policy's TTL.
		sharedKey := fmt.Sprintf("ratelimit:%d:%d:%s:%s:%s", maxReq, int64(window/time.Second), c.Request.Method, route, ip)

		allowed := true
		if shared != nil {
			ok, counted := shared.RateAllow(c.Request.Context(), sharedKey, maxReq, window)
			if counted {
				allowed = ok
			} else {
				allowed = localAllow(sharedKey) // Redis unavailable — preserve the same policy namespace
			}
		} else {
			allowed = localAllow(sharedKey)
		}

		if !allowed {
			retryAfterSeconds := int((window + time.Second - 1) / time.Second)
			c.Header("Retry-After", strconv.Itoa(retryAfterSeconds))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error":               "Please wait before trying again.",
				"code":                "EMID001",
				"retry_after_seconds": retryAfterSeconds,
			})
			return
		}
		c.Next()
	}
}
