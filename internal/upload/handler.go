package upload

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

var log = logger.New("UPLOAD", "STORAGE")
var _ = errcodes.EUpldFailed

type Handler struct {
	cfg *config.Config
	now func() time.Time
}

func NewHandler(cfg *config.Config) *Handler {
	return &Handler{cfg: cfg, now: time.Now}
}

// PresignedURL — POST /admin/uploads/presign
// Returns a short-lived signed PUT URL for the bucket selected by
// STORAGE_PROVIDER and the stable public URL to store on the product.
func (h *Handler) PresignedURL(c *gin.Context) {
	var req struct {
		Filename    string `json:"filename" binding:"required"`
		ContentType string `json:"content_type" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "filename and content_type required"})
		return
	}

	// Validate content_type
	allowedTypes := map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}
	if !allowedTypes[req.ContentType] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "content_type must be image/jpeg, image/png, or image/webp", "code": errcodes.EUpldInvalidFile.Code})
		return
	}

	// Derive extension from content_type
	extMap := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}
	ext := extMap[req.ContentType]
	slug := slugify(strings.TrimSuffix(req.Filename, filepath.Ext(req.Filename)))
	key := fmt.Sprintf("products/%s-%s%s", uuid.New().String()[:8], slug, ext)

	store, configured, storeErr := resolveStore(h.cfg)
	if storeErr != nil {
		log.ErrorWithCode("presign", errcodes.EUpldFailed.Code, "Upload storage is misconfigured", "provider", h.cfg.StorageProvider, "err", storeErr.Error())
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": storeErr.Error(), "code": errcodes.EUpldFailed.Code})
		return
	}
	if !configured {
		if h.cfg.Environment == "production" {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Upload storage is not configured", "code": errcodes.EUpldFailed.Code})
			return
		}
		// Local /tmp fallback for dev
		publicURL := fmt.Sprintf("http://localhost:%s/uploads/%s", h.cfg.Port, key)
		c.JSON(http.StatusOK, gin.H{
			"upload_url": publicURL,
			"public_url": publicURL,
			"key":        key,
			"mock":       true,
			"message":    "Storage not configured. Set the bucket for STORAGE_PROVIDER for real uploads.",
		})
		return
	}

	// Presigned PUT via stdlib SigV4 (see presign.go). Only the host header is
	// signed, so the browser may send its file Content-Type.
	c.JSON(http.StatusOK, gin.H{
		"upload_url": store.signedURL(http.MethodPut, key, uploadURLTTL, time.Now()),
		"public_url": store.publicURL(key),
		"key":        key,
	})
}

// Media — GET/HEAD /api/v1/media/*key
// Railway buckets cannot be public, so stable product-image URLs point here and
// are redirected to a short-lived signed bucket URL. The image bytes are served
// by the bucket, not proxied through this service.
func (h *Handler) Media(c *gin.Context) {
	if h.cfg.StorageProvider != config.StorageProviderRailway {
		c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
		return
	}
	key := strings.TrimPrefix(c.Param("key"), "/")
	if !mediaKeyPattern.MatchString(key) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
		return
	}
	store, configured, storeErr := resolveStore(h.cfg)
	if storeErr != nil || !configured {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Image storage is unavailable", "code": errcodes.EUpldFailed.Code})
		return
	}
	now := h.now().UTC()
	windowStart := now.Truncate(mediaSignWindow)
	cacheFor := windowStart.Add(mediaSignWindow).Sub(now)
	if cacheFor < minRedirectAge {
		cacheFor = minRedirectAge
	}
	c.Header("Cache-Control", fmt.Sprintf("public, max-age=%d", int(cacheFor/time.Second)))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Redirect(http.StatusFound, store.signedURL(http.MethodGet, key, mediaURLTTL, windowStart))
}

// DirectUpload — POST /admin/upload/image (multipart)
func (h *Handler) DirectUpload(c *gin.Context) {
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "File required. Use multipart form with 'file' field."})
		return
	}
	defer file.Close()

	if header.Size > 5*1024*1024 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "File too large. Max 5MB.", "code": errcodes.EUpldTooLarge.Code})
		return
	}

	ext := strings.ToLower(filepath.Ext(header.Filename))
	allowed := map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true}
	if !allowed[ext] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "File type not allowed. Use: jpg, jpeg, png, webp, gif"})
		return
	}

	uniqueName := fmt.Sprintf("%s-%d%s", uuid.New().String()[:8], time.Now().Unix(), ext)

	_, configured, storeErr := resolveStore(h.cfg)
	if !configured && storeErr == nil && h.cfg.Environment != "production" {
		uploadDir := "/tmp/ecom-uploads/products"
		os.MkdirAll(uploadDir, 0755)
		destPath := filepath.Join(uploadDir, uniqueName)
		dest, err := os.Create(destPath)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save file"})
			return
		}
		defer dest.Close()
		io.Copy(dest, file)

		publicURL := fmt.Sprintf("http://localhost:%s/uploads/products/%s", h.cfg.Port, uniqueName)
		c.JSON(http.StatusOK, gin.H{"public_url": publicURL, "filename": uniqueName, "size": header.Size, "mock": true})
		return
	}

	// Bucket uploads must use the presigned PUT flow. This endpoint has no bucket
	// upload client; returning a made-up URL would lose the image silently.
	c.JSON(http.StatusNotImplemented, gin.H{
		"error": "Direct upload is unavailable for bucket storage; request a presigned upload URL",
		"code":  errcodes.EUpldFailed.Code,
	})
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	result := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			result = append(result, c)
		} else {
			if len(result) > 0 && result[len(result)-1] != '-' {
				result = append(result, '-')
			}
		}
	}
	return strings.Trim(string(result), "-")
}
