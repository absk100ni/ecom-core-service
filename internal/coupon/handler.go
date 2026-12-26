package coupon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ecom-core-service/internal/models"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var log = logger.New("COUPON", "MGMT")

// Ensure errcodes is referenced
var _ = errcodes.ECpnNotFound

type Handler struct{ db *mongo.Database }

func NewHandler(db *mongo.Database) *Handler { return &Handler{db: db} }

// couponInput is the admin write shape. expires_at is a string so the admin UI
// can send either an RFC3339 timestamp or a plain YYYY-MM-DD date; a date is
// treated as valid through the end of that day in Indian Standard Time.
type couponInput struct {
	Code        *string `json:"code"`
	Type        *string `json:"type"`
	Value       *int    `json:"value"`
	MinOrder    *int    `json:"min_order"`
	MaxDiscount *int    `json:"max_discount"`
	UsageLimit  *int    `json:"usage_limit"`
	IsActive    *bool   `json:"is_active"`
	Description *string `json:"description"`
	ExpiresAt   *string `json:"expires_at"`
}

var couponExpiryZone = time.FixedZone("IST", 5*3600+30*60)

// parseCouponExpiry accepts RFC3339 or YYYY-MM-DD. An empty value returns the
// zero time so callers can apply their default.
func parseCouponExpiry(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed, nil
	}
	if parsed, err := time.ParseInLocation("2006-01-02", raw, couponExpiryZone); err == nil {
		return parsed.Add(24*time.Hour - time.Second), nil
	}
	return time.Time{}, fmt.Errorf("expires_at must be an RFC3339 timestamp or a YYYY-MM-DD date")
}

// Create — POST /admin/coupons
func (h *Handler) Create(c *gin.Context) {
	var input couponInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid data", "details": err.Error()})
		return
	}
	if input.Code == nil || strings.TrimSpace(*input.Code) == "" || input.Type == nil || input.Value == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "code, type and value are required"})
		return
	}
	coupon := models.Coupon{Code: *input.Code, Type: *input.Type, Value: *input.Value}
	if input.MinOrder != nil {
		coupon.MinOrder = *input.MinOrder
	}
	if input.MaxDiscount != nil {
		coupon.MaxDiscount = *input.MaxDiscount
	}
	if input.UsageLimit != nil {
		coupon.UsageLimit = *input.UsageLimit
	}
	if input.Description != nil {
		coupon.Description = *input.Description
	}
	if input.ExpiresAt != nil {
		expires, err := parseCouponExpiry(*input.ExpiresAt)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		coupon.ExpiresAt = expires
	}
	if coupon.UsageLimit < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Usage limit cannot be negative"})
		return
	}
	if coupon.Type != "percentage" && coupon.Type != "fixed" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Type must be 'percentage' or 'fixed'"})
		return
	}
	if coupon.Value <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Coupon value must be greater than 0"})
		return
	}
	if coupon.Type == "percentage" && (coupon.Value < 1 || coupon.Value > 100) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Percentage discount must be between 1 and 100"})
		return
	}
	if coupon.MaxDiscount < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Max discount cannot be negative"})
		return
	}
	if coupon.MinOrder < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Minimum order cannot be negative"})
		return
	}

	coupon.ID = uuid.New().String()
	coupon.Code = strings.ToUpper(strings.TrimSpace(coupon.Code))
	coupon.IsActive = true
	if input.IsActive != nil {
		coupon.IsActive = *input.IsActive
	}
	coupon.UsedCount = 0
	coupon.CreatedAt = time.Now()
	coupon.UpdatedAt = time.Now()
	if coupon.UsageLimit == 0 {
		coupon.UsageLimit = 1000
	}
	if coupon.ExpiresAt.IsZero() {
		coupon.ExpiresAt = time.Now().AddDate(0, 1, 0)
	}
	if !coupon.ExpiresAt.After(time.Now()) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Expiry must be in the future"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Check duplicate code
	count, _ := h.db.Collection("coupons").CountDocuments(ctx, bson.M{"code": coupon.Code})
	if count > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Coupon code already exists"})
		return
	}

	if _, err := h.db.Collection("coupons").InsertOne(ctx, coupon); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "Coupon code already exists"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create coupon"})
		return
	}
	c.Set("audit_resource_id", coupon.ID)
	c.JSON(http.StatusCreated, coupon)
}

// List — GET /admin/coupons
func (h *Handler) List(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{"deleted_at": bson.M{"$exists": false}}
	if c.Query("active") == "true" {
		filter["is_active"] = true
	}
	if c.Query("active") == "false" {
		filter["is_active"] = false
	}

	opts := options.Find().SetSort(bson.M{"created_at": -1})
	cursor, err := h.db.Collection("coupons").Find(ctx, filter, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch coupons"})
		return
	}
	defer cursor.Close(ctx)

	var coupons []models.Coupon
	if err := cursor.All(ctx, &coupons); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch coupons"})
		return
	}
	if coupons == nil {
		coupons = []models.Coupon{}
	}
	c.JSON(http.StatusOK, gin.H{"coupons": coupons, "total": len(coupons)})
}

// Get — GET /admin/coupons/:id
func (h *Handler) Get(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var coupon models.Coupon
	err := h.db.Collection("coupons").FindOne(ctx, bson.M{"_id": c.Param("id"), "deleted_at": bson.M{"$exists": false}}).Decode(&coupon)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Coupon not found"})
		return
	}
	c.JSON(http.StatusOK, coupon)
}

// Update — PUT /admin/coupons/:id
func (h *Handler) Update(c *gin.Context) {
	var input couponInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid data"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var current models.Coupon
	if err := h.db.Collection("coupons").FindOne(ctx, bson.M{"_id": c.Param("id"), "deleted_at": bson.M{"$exists": false}}).Decode(&current); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Coupon not found"})
		return
	}

	// Validate against the merged result so a partial update cannot leave the
	// coupon in a shape checkout would silently reject (string/null expiry,
	// zero usage limit, percentage above 100).
	next := current
	updates := bson.M{"updated_at": time.Now()}
	if input.Code != nil {
		code := strings.ToUpper(strings.TrimSpace(*input.Code))
		if code == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Coupon code is required"})
			return
		}
		if code != current.Code {
			duplicate, _ := h.db.Collection("coupons").CountDocuments(ctx, bson.M{"code": code, "_id": bson.M{"$ne": current.ID}})
			if duplicate > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "Coupon code already exists"})
				return
			}
		}
		next.Code, updates["code"] = code, code
	}
	if input.Type != nil {
		next.Type, updates["type"] = *input.Type, *input.Type
	}
	if input.Value != nil {
		next.Value, updates["value"] = *input.Value, *input.Value
	}
	if input.MinOrder != nil {
		next.MinOrder, updates["min_order"] = *input.MinOrder, *input.MinOrder
	}
	if input.MaxDiscount != nil {
		next.MaxDiscount, updates["max_discount"] = *input.MaxDiscount, *input.MaxDiscount
	}
	if input.UsageLimit != nil {
		limit := *input.UsageLimit
		if limit == 0 {
			limit = current.UsageLimit // blank in the form means "leave unchanged"
		}
		next.UsageLimit, updates["usage_limit"] = limit, limit
	}
	if input.IsActive != nil {
		next.IsActive, updates["is_active"] = *input.IsActive, *input.IsActive
	}
	if input.Description != nil {
		next.Description, updates["description"] = *input.Description, *input.Description
	}
	if input.ExpiresAt != nil {
		expires, err := parseCouponExpiry(*input.ExpiresAt)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if !expires.IsZero() {
			next.ExpiresAt, updates["expires_at"] = expires, expires
		}
	}

	if next.Type != "percentage" && next.Type != "fixed" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Type must be 'percentage' or 'fixed'"})
		return
	}
	if next.Value <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Coupon value must be greater than 0"})
		return
	}
	if next.Type == "percentage" && (next.Value < 1 || next.Value > 100) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Percentage discount must be between 1 and 100"})
		return
	}
	if next.MaxDiscount < 0 || next.MinOrder < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Minimum order and max discount cannot be negative"})
		return
	}
	if next.UsageLimit <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Usage limit must be greater than 0"})
		return
	}
	if next.IsActive && !next.ExpiresAt.After(time.Now()) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "An active coupon needs an expiry in the future"})
		return
	}

	result, err := h.db.Collection("coupons").UpdateOne(ctx, bson.M{"_id": current.ID, "deleted_at": bson.M{"$exists": false}}, bson.M{"$set": updates})
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Coupon not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Coupon updated"})
}

// Delete — DELETE /admin/coupons/:id (soft archive, hidden from admin lists)
func (h *Handler) Delete(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	now := time.Now()
	result, err := h.db.Collection("coupons").UpdateOne(ctx,
		bson.M{"_id": c.Param("id"), "deleted_at": bson.M{"$exists": false}},
		bson.M{"$set": bson.M{"is_active": false, "deleted_at": now, "updated_at": now}},
	)
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Coupon not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Coupon deleted"})
}

// Validate — POST /coupons/validate (customer-facing)
func (h *Handler) Validate(c *gin.Context) {
	var req struct {
		Code     string `json:"code" binding:"required"`
		Subtotal int    `json:"subtotal" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Code and subtotal required"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var coupon models.Coupon
	code := strings.ToUpper(strings.TrimSpace(req.Code))
	err := h.db.Collection("coupons").FindOne(ctx, bson.M{"code": code, "is_active": true, "deleted_at": bson.M{"$exists": false}}).Decode(&coupon)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invalid coupon code"})
		return
	}

	// Validate
	if time.Now().After(coupon.ExpiresAt) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Coupon has expired"})
		return
	}
	if coupon.UsedCount >= coupon.UsageLimit {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Coupon usage limit reached"})
		return
	}
	if req.Subtotal < coupon.MinOrder {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Minimum order amount not met", "min_order": coupon.MinOrder})
		return
	}

	// Calculate discount
	discount := 0
	if coupon.Type == "percentage" {
		discount = req.Subtotal * coupon.Value / 100
		if rem := discount % 100; rem != 0 {
			discount += 100 - rem // whole rupees — must match order-create rounding
		}
		if coupon.MaxDiscount > 0 && discount > coupon.MaxDiscount {
			discount = coupon.MaxDiscount
		}
		if discount > req.Subtotal {
			discount = req.Subtotal
		}
	} else {
		discount = coupon.Value
		if discount > req.Subtotal {
			discount = req.Subtotal
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"valid": true, "coupon": coupon, "discount": discount,
		"final_amount": req.Subtotal - discount,
	})
}
