package product

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"
	"ecom-core-service/pkg/cache"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var log = logger.New("PRODUCT", "CATALOG")
var _ = errcodes.EProdNotFound
var hsnCodePattern = regexp.MustCompile(`^\d{4,8}$`)
var requiredCSVColumns = []string{"name", "price_paise", "category", "stock", "weight", "length_cm", "width_cm", "height_cm"}

func parseRequiredNonNegativeInt(value string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, fmt.Errorf("value is required")
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("value must be a non-negative integer")
	}
	return n, nil
}

// Cache TTLs — short enough that admin edits show up quickly, long enough to absorb the
// storefront read storm. Writes also bust the relevant cache (see invalidate*).
const (
	productListTTL = 60 * time.Second
	categoryTTL    = 5 * time.Minute
)

type Handler struct {
	db    *mongo.Database
	cache *cache.Cache
	cfg   *config.Config
}

func NewHandler(db *mongo.Database, c *cache.Cache, cfg *config.Config) *Handler {
	return &Handler{db: db, cache: c, cfg: cfg}
}

func (h *Handler) gstRegistered() bool {
	return h.cfg != nil && h.cfg.BusinessGSTRegistered
}

func (h *Handler) validateProductTax(gstPercent int, hsnCode string) error {
	if !h.gstRegistered() {
		if gstPercent != 0 || strings.TrimSpace(hsnCode) != "" {
			return fmt.Errorf("GST percentage and HSN code must be empty when the business is not GST registered")
		}
		return nil
	}
	if gstPercent <= 0 || gstPercent > 100 {
		return fmt.Errorf("GST percentage must be between 1 and 100")
	}
	if !hsnCodePattern.MatchString(hsnCode) {
		return fmt.Errorf("HSN code must contain 4 to 8 digits")
	}
	return nil
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	re := regexp.MustCompile(`[^a-z0-9]+`)
	return strings.Trim(re.ReplaceAllString(s, "-"), "-")
}

func generateSKU(category, name string) string {
	catPart := strings.ToUpper(slugify(category))
	if len(catPart) > 3 {
		catPart = catPart[:3]
	}
	namePart := strings.ToUpper(slugify(name))
	if len(namePart) > 5 {
		namePart = namePart[:5]
	}
	return fmt.Sprintf("%s-%s-%04d", catPart, namePart, rand.Intn(10000))
}

// ==================== PUBLIC ENDPOINTS ====================

// List — GET /products?category=&search=&page=&limit=&sort=
func (h *Handler) List(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Serve cached storefront listings keyed by the full query string. Busted on any
	// product write (see invalidateProductCache).
	cacheKey := "products:list:" + c.Request.URL.RawQuery
	if cached, ok := h.cache.Get(ctx, cacheKey); ok {
		c.Header("X-Cache", "HIT")
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(cached))
		return
	}

	filter := bson.M{"is_active": true}
	if cat := c.Query("category"); cat != "" {
		// Look up the category to check if it has children — include descendants
		var matchedCat models.Category
		catFilter := bson.M{"$or": []bson.M{{"slug": cat}, {"_id": cat}}, "is_active": true}
		if err := h.db.Collection("categories").FindOne(ctx, catFilter).Decode(&matchedCat); err == nil {
			slugs := CollectDescendantSlugs(ctx, h.db, matchedCat)
			if len(slugs) > 1 {
				filter["category"] = bson.M{"$in": slugs}
			} else {
				filter["category"] = matchedCat.Slug
			}
		} else {
			filter["category"] = cat
		}
	}
	isTextSearch := false
	if search := c.Query("search"); search != "" {
		// Indexed full-text search via the "product_text" index, instead of an
		// un-indexable case-insensitive $regex collection scan.
		filter["$text"] = bson.M{"$search": search}
		isTextSearch = true
	}
	if tag := c.Query("tag"); tag != "" {
		filter["tags"] = tag
	}

	// Price filter
	priceFilter := bson.M{}
	if minPrice := c.Query("min_price"); minPrice != "" {
		var mp int
		fmt.Sscanf(minPrice, "%d", &mp)
		priceFilter["$gte"] = mp
	}
	if maxPrice := c.Query("max_price"); maxPrice != "" {
		var mp int
		fmt.Sscanf(maxPrice, "%d", &mp)
		priceFilter["$lte"] = mp
	}
	if len(priceFilter) > 0 {
		filter["price"] = priceFilter
	}

	// Pagination
	page, limit := 1, 12
	if p := c.Query("page"); p != "" {
		fmt.Sscanf(p, "%d", &page)
	}
	if l := c.Query("limit"); l != "" {
		fmt.Sscanf(l, "%d", &limit)
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 12
	}
	skip := int64((page - 1) * limit)

	total, _ := h.db.Collection("products").CountDocuments(ctx, filter)

	// Sort. An explicit sort= always wins; otherwise a text search defaults to relevance
	// (text score) ordering, and a plain listing defaults to newest-first.
	sortExplicit := c.Query("sort")
	var sortField bson.D
	switch sortExplicit {
	case "price_asc":
		sortField = bson.D{{Key: "price", Value: 1}}
	case "price_desc":
		sortField = bson.D{{Key: "price", Value: -1}}
	case "name_asc":
		sortField = bson.D{{Key: "name", Value: 1}}
	case "name_desc":
		sortField = bson.D{{Key: "name", Value: -1}}
	case "newest":
		sortField = bson.D{{Key: "created_at", Value: -1}}
	case "oldest":
		sortField = bson.D{{Key: "created_at", Value: 1}}
	default:
		if isTextSearch {
			sortField = bson.D{{Key: "score", Value: bson.M{"$meta": "textScore"}}}
		} else {
			sortField = bson.D{{Key: "created_at", Value: -1}}
		}
	}

	opts := options.Find().SetSort(sortField).SetSkip(skip).SetLimit(int64(limit))
	if isTextSearch {
		// Required to sort by the computed relevance score.
		opts.SetProjection(bson.M{"score": bson.M{"$meta": "textScore"}})
	}
	cursor, err := h.db.Collection("products").Find(ctx, filter, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch products"})
		return
	}
	defer cursor.Close(ctx)

	var products []models.Product
	cursor.All(ctx, &products)
	if products == nil {
		products = []models.Product{}
	}

	totalPages := int(total) / limit
	if int(total)%limit > 0 {
		totalPages++
	}

	resp := gin.H{
		"products": products, "total": total,
		"page": page, "limit": limit, "total_pages": totalPages,
	}
	if payload, err := json.Marshal(resp); err == nil {
		h.cache.Set(ctx, cacheKey, string(payload), productListTTL)
		c.Header("X-Cache", "MISS")
		c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// Get — GET /products/:id
func (h *Handler) Get(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	id := c.Param("id")
	var product models.Product
	err := h.db.Collection("products").FindOne(ctx, bson.M{
		"$or":       []bson.M{{"_id": id}, {"slug": id}},
		"is_active": true,
	}).Decode(&product)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
		return
	}
	c.JSON(http.StatusOK, product)
}

// ListCategories — GET /categories
func (h *Handler) ListCategories(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const cacheKey = "categories:active"
	if cached, ok := h.cache.Get(ctx, cacheKey); ok {
		c.Header("X-Cache", "HIT")
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(cached))
		return
	}

	opts := options.Find().SetSort(bson.D{{Key: "sort_order", Value: 1}, {Key: "name", Value: 1}})
	cursor, err := h.db.Collection("categories").Find(ctx, bson.M{"is_active": true}, opts)
	if err != nil {
		log.ErrorWithCode("LIST_CATEGORIES", errcodes.ECatListFailed.Code, "Categories find failed", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch categories"})
		return
	}
	defer cursor.Close(ctx)
	var cats []models.Category
	cursor.All(ctx, &cats)
	if cats == nil {
		cats = []models.Category{}
	}

	resp := gin.H{"categories": cats}
	if payload, err := json.Marshal(resp); err == nil {
		h.cache.Set(ctx, cacheKey, string(payload), categoryTTL)
		c.Header("X-Cache", "MISS")
		c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// invalidateProductCache clears cached product listings after a write. Listings vary by
// query string, so we delete by prefix; categories have a single key.
func (h *Handler) invalidateProductCache(ctx context.Context) {
	h.cache.DeleteByPrefix(ctx, "products:list:")
}

// ==================== ADMIN PRODUCT ENDPOINTS ====================

func (h *Handler) activeCategoryExists(ctx context.Context, reference string) bool {
	if strings.TrimSpace(reference) == "" {
		return false
	}
	count, err := h.db.Collection("categories").CountDocuments(ctx, bson.M{
		"is_active": true,
		"$or":       []bson.M{{"_id": reference}, {"slug": reference}},
	})
	return err == nil && count > 0
}

// Create — POST /admin/products
func (h *Handler) Create(c *gin.Context) {
	var product models.Product
	if err := c.ShouldBindJSON(&product); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid product data", "details": err.Error()})
		return
	}

	// Validation
	if product.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Product name is required"})
		return
	}
	if product.Price <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Price must be greater than 0 (in paise)"})
		return
	}
	if product.Stock < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Stock cannot be negative"})
		return
	}
	if product.Weight <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Product weight must be greater than 0 grams"})
		return
	}
	if product.LengthCM <= 0 || product.WidthCM <= 0 || product.HeightCM <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Product package length, width, and height must be greater than 0 cm"})
		return
	}
	if taxErr := h.validateProductTax(product.GSTPercent, product.HSNCode); taxErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": taxErr.Error()})
		return
	}
	if product.Category == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Category is required"})
		return
	}
	if product.CompareAt < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Compare-at price (MRP) cannot be negative"})
		return
	}
	if product.CompareAt > 0 && product.CompareAt < product.Price {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Compare-at price must be greater than selling price"})
		return
	}

	product.ID = uuid.New().String()
	if product.Slug == "" {
		product.Slug = slugify(product.Name)
	}
	if product.SKU == "" {
		product.SKU = generateSKU(product.Category, product.Name)
	}
	product.IsActive = true
	product.Version = 1
	product.CreatedAt = time.Now()
	product.UpdatedAt = time.Now()
	if product.Images == nil {
		product.Images = []string{}
	}
	if product.Variants == nil {
		product.Variants = []models.Variant{}
	}
	if product.Tags == nil {
		product.Tags = []string{}
	}

	// Generate variant IDs if missing and reject incomplete option records.
	seenVariantIDs := map[string]bool{}
	for i := range product.Variants {
		variant := &product.Variants[i]
		if variant.Name == "" || variant.Value == "" || variant.Stock < 0 || variant.Price < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Each variant requires name, value, non-negative stock, and non-negative price"})
			return
		}
		if variant.ID == "" {
			variant.ID = uuid.New().String()
		}
		if seenVariantIDs[variant.ID] {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Variant IDs must be unique within a product"})
			return
		}
		seenVariantIDs[variant.ID] = true
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if !h.activeCategoryExists(ctx, product.Category) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Select an active category"})
		return
	}

	// Check slug uniqueness
	count, _ := h.db.Collection("products").CountDocuments(ctx, bson.M{"slug": product.Slug})
	if count > 0 {
		product.Slug = product.Slug + "-" + uuid.New().String()[:4]
	}

	if _, err := h.db.Collection("products").InsertOne(ctx, product); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create product"})
		return
	}
	h.invalidateProductCache(ctx)
	c.Set("audit_resource_id", product.ID)
	c.JSON(http.StatusCreated, product)
}

// Update — PUT /admin/products/:id
func (h *Handler) Update(c *gin.Context) {
	id := c.Param("id")
	var updates map[string]interface{}
	if err := c.ShouldBindJSON(&updates); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid data"})
		return
	}
	expectedVersion := 0
	if raw, ok := updates["version"].(float64); ok {
		expectedVersion = int(raw)
	}
	delete(updates, "version")
	updates["updated_at"] = time.Now()
	delete(updates, "_id")
	delete(updates, "id")

	// Validate price if provided
	if price, ok := updates["price"]; ok {
		if p, ok := price.(float64); ok && p <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Price must be greater than 0"})
			return
		}
	}
	if stock, ok := updates["stock"]; ok {
		if s, ok := stock.(float64); ok && s < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Stock cannot be negative"})
			return
		}
	}
	if weight, ok := updates["weight"]; ok {
		if value, ok := weight.(float64); ok && value <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Product weight must be greater than 0 grams"})
			return
		}
	}
	for _, field := range []string{"length_cm", "width_cm", "height_cm"} {
		if raw, ok := updates[field]; ok {
			if value, ok := raw.(float64); ok && value <= 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Product package dimensions must be greater than 0 cm"})
				return
			}
		}
	}
	if raw, ok := updates["gst_percent"]; ok {
		value, valid := raw.(float64)
		if !valid || (!h.gstRegistered() && value != 0) || (h.gstRegistered() && (value <= 0 || value > 100)) {
			message := "GST percentage must be between 1 and 100"
			if !h.gstRegistered() {
				message = "GST percentage must be 0 when the business is not GST registered"
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": message})
			return
		}
	}
	if raw, ok := updates["hsn_code"]; ok {
		value, valid := raw.(string)
		if !valid || (!h.gstRegistered() && strings.TrimSpace(value) != "") || (h.gstRegistered() && !hsnCodePattern.MatchString(value)) {
			message := "HSN code must contain 4 to 8 digits"
			if !h.gstRegistered() {
				message = "HSN code must be empty when the business is not GST registered"
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": message})
			return
		}
	}
	if raw, ok := updates["variants"]; ok {
		encoded, marshalErr := json.Marshal(raw)
		var variants []models.Variant
		if marshalErr != nil || json.Unmarshal(encoded, &variants) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid product variants"})
			return
		}
		seen := map[string]bool{}
		for _, variant := range variants {
			if variant.ID == "" || variant.Name == "" || variant.Value == "" || variant.Stock < 0 || variant.Price < 0 || seen[variant.ID] {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Each updated variant requires a unique id, name, value, and non-negative stock and price"})
				return
			}
			seen[variant.ID] = true
		}
	}
	if name, ok := updates["name"]; ok {
		if value, valid := name.(string); !valid || strings.TrimSpace(value) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Product name is required"})
			return
		}
	}
	if raw, ok := updates["advance_percent"]; ok && raw != nil {
		if value, valid := raw.(float64); !valid || value < 0 || value > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Advance percentage must be between 0 and 100"})
			return
		}
	}
	if ca, ok := updates["compare_at_price"]; ok {
		if v, ok := ca.(float64); ok && v < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Compare-at price (MRP) cannot be negative"})
			return
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var current models.Product
	if err := h.db.Collection("products").FindOne(ctx, bson.M{"_id": id}).Decode(&current); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
		return
	}
	if category, ok := updates["category"].(string); ok && !h.activeCategoryExists(ctx, category) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Select an active category"})
		return
	}
	newPrice := current.Price
	newCompareAt := current.CompareAt
	if value, ok := updates["price"].(float64); ok {
		newPrice = int(value)
	}
	if value, ok := updates["compare_at_price"].(float64); ok {
		newCompareAt = int(value)
	}
	if newCompareAt > 0 && newCompareAt < newPrice {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Compare-at price must be greater than or equal to selling price"})
		return
	}

	versionFilter := bson.M{"_id": id, "$or": []bson.M{{"version": expectedVersion}, {"version": bson.M{"$exists": false}}}}
	result, err := h.db.Collection("products").UpdateOne(ctx, versionFilter, bson.M{"$set": updates, "$inc": bson.M{"version": 1}})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Product update failed"})
		return
	}
	if result.MatchedCount == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Product changed concurrently. Refresh and review the latest values."})
		return
	}
	h.invalidateProductCache(ctx)
	c.JSON(http.StatusOK, gin.H{"message": "Product updated"})
}

// Delete — DELETE /admin/products/:id (soft delete)
func (h *Handler) Delete(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	result, err := h.db.Collection("products").UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"is_active": false, "updated_at": time.Now()}})
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
		return
	}
	h.invalidateProductCache(ctx)
	c.JSON(http.StatusOK, gin.H{"message": "Product deleted (soft)"})
}

// ==================== ADMIN CATEGORY ENDPOINTS ====================

// CreateCategory — POST /admin/categories
func (h *Handler) CreateCategory(c *gin.Context) {
	rawBody, err := c.GetRawData()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid category data"})
		return
	}
	var cat models.Category
	if err := json.Unmarshal(rawBody, &cat); err != nil || strings.TrimSpace(cat.Name) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Category name is required"})
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(rawBody, &fields)
	if _, supplied := fields["is_active"]; !supplied {
		cat.IsActive = true
	}
	cat.ID = uuid.New().String()
	cat.Name = strings.TrimSpace(cat.Name)
	if cat.Slug == "" {
		cat.Slug = slugify(cat.Name)
	} else {
		cat.Slug = slugify(cat.Slug)
	}
	if cat.Slug == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Category slug is required"})
		return
	}
	if cat.SortOrder < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Sort order cannot be negative"})
		return
	}
	cat.CreatedAt = time.Now()
	cat.UpdatedAt = time.Now()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Hierarchy: compute level and path from parent
	if cat.ParentID != "" {
		var parent models.Category
		err := h.db.Collection("categories").FindOne(ctx, bson.M{"_id": cat.ParentID}).Decode(&parent)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Parent category not found", "code": errcodes.ECatNotFound.Code})
			return
		}
		if !parent.IsActive {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Parent category is not active", "code": errcodes.ECatNotFound.Code})
			return
		}
		cat.Level = parent.Level + 1
		if cat.Level > 3 {
			c.JSON(http.StatusBadRequest, gin.H{"error": errcodes.ECatMaxDepth.Message, "code": errcodes.ECatMaxDepth.Code})
			return
		}
		if parent.Path == "" {
			cat.Path = parent.ID
		} else {
			cat.Path = parent.Path + "/" + parent.ID
		}
	} else {
		cat.Level = 1
		cat.Path = ""
	}

	// Duplicate check
	count, _ := h.db.Collection("categories").CountDocuments(ctx, bson.M{"slug": cat.Slug})
	if count > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Category already exists", "code": errcodes.ECatSlugConflict.Code})
		return
	}

	if _, err := h.db.Collection("categories").InsertOne(ctx, cat); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "Category already exists", "code": errcodes.ECatSlugConflict.Code})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Category could not be created"})
		return
	}
	h.invalidateCategoryCache(ctx)
	c.Set("audit_resource_id", cat.ID)
	c.JSON(http.StatusCreated, cat)
}

// UpdateCategory — PUT /admin/categories/:id
func (h *Handler) UpdateCategory(c *gin.Context) {
	id := c.Param("id")
	var updates map[string]interface{}
	if err := c.ShouldBindJSON(&updates); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid data"})
		return
	}
	updates["updated_at"] = time.Now()
	delete(updates, "_id")
	delete(updates, "id")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var current models.Category
	if err := h.db.Collection("categories").FindOne(ctx, bson.M{"_id": id}).Decode(&current); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found", "code": errcodes.ECatNotFound.Code})
		return
	}
	delete(updates, "level")
	delete(updates, "path")
	delete(updates, "created_at")
	if rawName, ok := updates["name"]; ok {
		name, valid := rawName.(string)
		if !valid || strings.TrimSpace(name) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Category name is required"})
			return
		}
		updates["name"] = strings.TrimSpace(name)
	}
	if rawSlug, ok := updates["slug"]; ok {
		slug, valid := rawSlug.(string)
		if !valid || slugify(slug) != current.Slug {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Category slug cannot be changed after creation"})
			return
		}
		delete(updates, "slug")
	}
	if rawSort, ok := updates["sort_order"].(float64); ok && rawSort < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Sort order cannot be negative"})
		return
	}

	// If parent_id is being changed, validate hierarchy constraints
	if newParentID, ok := updates["parent_id"]; ok {

		parentIDStr, _ := newParentID.(string)

		// Cycle check: parent cannot be self
		if parentIDStr == id {
			c.JSON(http.StatusBadRequest, gin.H{"error": errcodes.ECatCycle.Message, "code": errcodes.ECatCycle.Code})
			return
		}

		if parentIDStr != "" {
			var parent models.Category
			if err := h.db.Collection("categories").FindOne(ctx, bson.M{"_id": parentIDStr}).Decode(&parent); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Parent category not found", "code": errcodes.ECatNotFound.Code})
				return
			}
			if !parent.IsActive {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Parent category is not active"})
				return
			}

			// Cycle check: parent cannot be a descendant of this category
			if isDescendant(parent, id) {
				c.JSON(http.StatusBadRequest, gin.H{"error": errcodes.ECatCycle.Message, "code": errcodes.ECatCycle.Code})
				return
			}

			newLevel := parent.Level + 1
			if newLevel > 3 {
				c.JSON(http.StatusBadRequest, gin.H{"error": errcodes.ECatMaxDepth.Message, "code": errcodes.ECatMaxDepth.Code})
				return
			}

			// Check that existing descendants won't exceed depth 3
			maxDescendantDepth := h.maxDescendantLevel(ctx, id)
			depthBelow := maxDescendantDepth - current.Level
			if newLevel+depthBelow > 3 {
				c.JSON(http.StatusBadRequest, gin.H{"error": errcodes.ECatMaxDepth.Message, "code": errcodes.ECatMaxDepth.Code})
				return
			}

			var newPath string
			if parent.Path == "" {
				newPath = parent.ID
			} else {
				newPath = parent.Path + "/" + parent.ID
			}
			updates["level"] = newLevel
			updates["path"] = newPath
		} else {
			// Moving to root
			updates["level"] = 1
			updates["path"] = ""
		}
	}

	result, err := h.db.Collection("categories").UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": updates})
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found", "code": errcodes.ECatNotFound.Code})
		return
	}
	if _, parentChanged := updates["parent_id"]; parentChanged {
		var moved models.Category
		readErr := h.db.Collection("categories").FindOne(ctx, bson.M{"_id": id}).Decode(&moved)
		var rebuildErr error
		if readErr == nil {
			rebuildErr = h.rebuildDescendantHierarchy(ctx, moved)
		}
		if readErr != nil || rebuildErr != nil {
			h.invalidateCategoryCache(ctx)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Category moved, but descendants could not be updated. Retry before further category changes."})
			return
		}
	}
	h.invalidateCategoryCache(ctx)
	c.JSON(http.StatusOK, gin.H{"message": "Category updated"})
}

// DeleteCategory — DELETE /admin/categories/:id (soft)
func (h *Handler) DeleteCategory(c *gin.Context) {
	id := c.Param("id")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Reject if category has active children
	childCount, _ := h.db.Collection("categories").CountDocuments(ctx, bson.M{
		"parent_id": id,
		"is_active": true,
	})
	if childCount > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": errcodes.ECatHasChildren.Message, "code": errcodes.ECatHasChildren.Code})
		return
	}

	var category models.Category
	if err := h.db.Collection("categories").FindOne(ctx, bson.M{"_id": id}).Decode(&category); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found", "code": errcodes.ECatNotFound.Code})
		return
	}
	productCount, err := h.db.Collection("products").CountDocuments(ctx, bson.M{
		"is_active": true,
		"category":  bson.M{"$in": []string{category.ID, category.Slug}},
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Category usage could not be checked"})
		return
	}
	if productCount > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Move or deactivate the products in this category before deleting it"})
		return
	}

	result, err := h.db.Collection("categories").UpdateOne(ctx, bson.M{"_id": id},
		bson.M{"$set": bson.M{"is_active": false, "updated_at": time.Now()}})
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found", "code": errcodes.ECatNotFound.Code})
		return
	}
	h.invalidateCategoryCache(ctx)
	c.JSON(http.StatusOK, gin.H{"message": "Category deleted"})
}

// ==================== CATEGORY TREE ====================

// CategoryTree — GET /categories/tree (nested JSON)
func (h *Handler) CategoryTree(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const cacheKey = "categories:tree"
	if cached, ok := h.cache.Get(ctx, cacheKey); ok {
		c.Header("X-Cache", "HIT")
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(cached))
		return
	}

	opts := options.Find().SetSort(bson.D{{Key: "sort_order", Value: 1}, {Key: "name", Value: 1}})
	cursor, err := h.db.Collection("categories").Find(ctx, bson.M{"is_active": true}, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch categories", "code": errcodes.ECatTreeFailed.Code})
		return
	}
	defer cursor.Close(ctx)

	var cats []models.Category
	if err := cursor.All(ctx, &cats); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to decode categories", "code": errcodes.ECatTreeFailed.Code})
		return
	}
	if cats == nil {
		cats = []models.Category{}
	}

	tree := BuildCategoryTree(cats)
	resp := gin.H{"categories": tree}
	if payload, err := json.Marshal(resp); err == nil {
		h.cache.Set(ctx, cacheKey, string(payload), categoryTTL)
		c.Header("X-Cache", "MISS")
		c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// AdminCategoryTree includes inactive categories so operators can restore them.
func (h *Handler) AdminCategoryTree(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	opts := options.Find().SetSort(bson.D{{Key: "sort_order", Value: 1}, {Key: "name", Value: 1}})
	cursor, err := h.db.Collection("categories").Find(ctx, bson.M{}, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Categories could not be loaded"})
		return
	}
	defer cursor.Close(ctx)
	var categories []models.Category
	if err := cursor.All(ctx, &categories); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Categories could not be loaded"})
		return
	}
	if categories == nil {
		categories = []models.Category{}
	}
	c.JSON(http.StatusOK, gin.H{"categories": BuildCategoryTree(categories)})
}

// CategoryTreeNode is the nested response shape for GET /categories/tree.
type CategoryTreeNode struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Slug      string             `json:"slug"`
	ParentID  string             `json:"parent_id,omitempty"`
	Image     string             `json:"image,omitempty"`
	Level     int                `json:"level"`
	SortOrder int                `json:"sort_order"`
	IsActive  bool               `json:"is_active"`
	Children  []CategoryTreeNode `json:"children"`
}

// BuildCategoryTree assembles a nested tree from a flat list in one pass (exported for tests).
func BuildCategoryTree(cats []models.Category) []CategoryTreeNode {
	nodeMap := make(map[string]*CategoryTreeNode, len(cats))
	var roots []CategoryTreeNode

	// Create nodes
	for i := range cats {
		nodeMap[cats[i].ID] = &CategoryTreeNode{
			ID: cats[i].ID, Name: cats[i].Name, Slug: cats[i].Slug, ParentID: cats[i].ParentID,
			Image: cats[i].Image, Level: cats[i].Level, SortOrder: cats[i].SortOrder, IsActive: cats[i].IsActive, Children: []CategoryTreeNode{},
		}
	}

	// Link children to parents
	for i := range cats {
		node := nodeMap[cats[i].ID]
		if cats[i].ParentID == "" || nodeMap[cats[i].ParentID] == nil {
			roots = append(roots, *node)
		} else {
			parent := nodeMap[cats[i].ParentID]
			parent.Children = append(parent.Children, *node)
		}
	}

	// The above creates copies; rebuild with correct children by doing a second pass
	// Actually, since Go copies, we need a pointer-based approach. Let's redo properly.
	type ptrNode struct {
		CategoryTreeNode
		children []*ptrNode
	}
	ptrMap := make(map[string]*ptrNode, len(cats))
	for i := range cats {
		ptrMap[cats[i].ID] = &ptrNode{
			CategoryTreeNode: CategoryTreeNode{
				ID: cats[i].ID, Name: cats[i].Name, Slug: cats[i].Slug,
				Image: cats[i].Image, Level: cats[i].Level, Children: []CategoryTreeNode{},
			},
		}
	}
	var rootPtrs []*ptrNode
	for i := range cats {
		pn := ptrMap[cats[i].ID]
		if cats[i].ParentID == "" || ptrMap[cats[i].ParentID] == nil {
			rootPtrs = append(rootPtrs, pn)
		} else {
			ptrMap[cats[i].ParentID].children = append(ptrMap[cats[i].ParentID].children, pn)
		}
	}

	var flatten func(pn *ptrNode) CategoryTreeNode
	flatten = func(pn *ptrNode) CategoryTreeNode {
		node := pn.CategoryTreeNode
		node.Children = make([]CategoryTreeNode, 0, len(pn.children))
		for _, ch := range pn.children {
			node.Children = append(node.Children, flatten(ch))
		}
		return node
	}

	result := make([]CategoryTreeNode, 0, len(rootPtrs))
	for _, rp := range rootPtrs {
		result = append(result, flatten(rp))
	}
	if result == nil {
		result = []CategoryTreeNode{}
	}
	return result
}

// ==================== SEARCH SUGGEST ====================

// Suggest — GET /search/suggest?q=<term>
func (h *Handler) Suggest(c *gin.Context) {
	q := strings.TrimSpace(c.Query("q"))
	if len(q) < 2 {
		c.JSON(http.StatusOK, gin.H{"suggestions": []interface{}{}, "total": 0})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cacheKey := "suggest:" + strings.ToLower(q)
	if cached, ok := h.cache.Get(ctx, cacheKey); ok {
		c.Header("X-Cache", "HIT")
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(cached))
		return
	}

	const limit = 8
	seen := make(map[string]bool)
	var results []gin.H

	// 1. Prefix match (anchored case-insensitive regex on name)
	escaped := regexp.QuoteMeta(q)
	prefixFilter := bson.M{
		"is_active": true,
		"name":      bson.M{"$regex": "^" + escaped, "$options": "i"},
	}
	prefixOpts := options.Find().SetLimit(int64(limit)).
		SetProjection(bson.M{"_id": 1, "name": 1, "slug": 1, "price": 1, "thumbnail": 1, "category": 1})
	cursor, err := h.db.Collection("products").Find(ctx, prefixFilter, prefixOpts)
	if err == nil {
		defer cursor.Close(ctx)
		for cursor.Next(ctx) {
			var p models.Product
			cursor.Decode(&p)
			if !seen[p.ID] {
				seen[p.ID] = true
				results = append(results, gin.H{
					"id": p.ID, "name": p.Name, "slug": p.Slug,
					"price": p.Price, "image": p.Thumbnail, "category": p.Category,
				})
			}
		}
	}

	// 2. Text search fallback to fill up to 8
	if len(results) < limit {
		remaining := int64(limit - len(results))
		textFilter := bson.M{"is_active": true, "$text": bson.M{"$search": q}}
		textOpts := options.Find().SetLimit(remaining).
			SetSort(bson.D{{Key: "score", Value: bson.M{"$meta": "textScore"}}}).
			SetProjection(bson.M{"_id": 1, "name": 1, "slug": 1, "price": 1, "thumbnail": 1, "category": 1, "score": bson.M{"$meta": "textScore"}})
		cur2, err2 := h.db.Collection("products").Find(ctx, textFilter, textOpts)
		if err2 == nil {
			defer cur2.Close(ctx)
			for cur2.Next(ctx) {
				var p models.Product
				cur2.Decode(&p)
				if !seen[p.ID] {
					seen[p.ID] = true
					results = append(results, gin.H{
						"id": p.ID, "name": p.Name, "slug": p.Slug,
						"price": p.Price, "image": p.Thumbnail, "category": p.Category,
					})
				}
				if len(results) >= limit {
					break
				}
			}
		}
	}

	if results == nil {
		results = []gin.H{}
	}
	resp := gin.H{"suggestions": results, "total": len(results)}
	if payload, err := json.Marshal(resp); err == nil {
		h.cache.Set(ctx, cacheKey, string(payload), 60*time.Second)
		c.Header("X-Cache", "MISS")
		c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// ==================== HIERARCHY HELPERS ====================

// isDescendant checks if a category's path contains the given ancestor ID.
func isDescendant(cat models.Category, ancestorID string) bool {
	if cat.Path == "" {
		return false
	}
	parts := strings.Split(cat.Path, "/")
	for _, p := range parts {
		if p == ancestorID {
			return true
		}
	}
	return cat.ParentID == ancestorID
}

// maxDescendantLevel returns the deepest level among descendants of the given category.
func (h *Handler) maxDescendantLevel(ctx context.Context, catID string) int {
	// Find all categories whose path contains this catID
	filter := bson.M{
		"$or": []bson.M{
			{"parent_id": catID},
			{"path": bson.M{"$regex": catID}},
		},
	}
	cursor, err := h.db.Collection("categories").Find(ctx, filter, options.Find().SetProjection(bson.M{"level": 1}))
	if err != nil {
		return 0
	}
	defer cursor.Close(ctx)
	maxLevel := 0
	for cursor.Next(ctx) {
		var c models.Category
		cursor.Decode(&c)
		if c.Level > maxLevel {
			maxLevel = c.Level
		}
	}
	return maxLevel
}

func (h *Handler) rebuildDescendantHierarchy(ctx context.Context, parent models.Category) error {
	cursor, err := h.db.Collection("categories").Find(ctx, bson.M{"parent_id": parent.ID})
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	var children []models.Category
	if err := cursor.All(ctx, &children); err != nil {
		return err
	}
	for _, child := range children {
		child.Level = parent.Level + 1
		if parent.Path == "" {
			child.Path = parent.ID
		} else {
			child.Path = parent.Path + "/" + parent.ID
		}
		if child.Level > 3 {
			return fmt.Errorf("descendant %s would exceed maximum category depth", child.ID)
		}
		if _, err := h.db.Collection("categories").UpdateOne(ctx, bson.M{"_id": child.ID}, bson.M{"$set": bson.M{"level": child.Level, "path": child.Path, "updated_at": time.Now()}}); err != nil {
			return err
		}
		if err := h.rebuildDescendantHierarchy(ctx, child); err != nil {
			return err
		}
	}
	return nil
}

// CollectDescendantSlugs returns all descendant category slugs (including self) using path prefix match.
// Exported for use in product listing.
func CollectDescendantSlugs(ctx context.Context, db *mongo.Database, cat models.Category) []string {
	slugs := []string{cat.Slug}
	// Find categories whose path starts with (or contains) the parent's full path prefix
	var pathPrefix string
	if cat.Path == "" {
		pathPrefix = cat.ID
	} else {
		pathPrefix = cat.Path + "/" + cat.ID
	}
	filter := bson.M{
		"is_active": true,
		"$or": []bson.M{
			{"parent_id": cat.ID},
			{"path": bson.M{"$regex": "^" + regexp.QuoteMeta(pathPrefix)}},
		},
	}
	cursor, err := db.Collection("categories").Find(ctx, filter, options.Find().SetProjection(bson.M{"slug": 1}))
	if err != nil {
		return slugs
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var child models.Category
		cursor.Decode(&child)
		slugs = append(slugs, child.Slug)
	}
	return slugs
}

// invalidateCategoryCache clears both flat and tree category caches.
func (h *Handler) invalidateCategoryCache(ctx context.Context) {
	h.cache.Delete(ctx, "categories:active")
	h.cache.Delete(ctx, "categories:tree")
}

// ==================== BULK OPERATIONS ====================

// BulkUploadCSV — POST /admin/products/upload-csv
func (h *Handler) BulkUploadCSV(c *gin.Context) {
	file, _, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "CSV file required"})
		return
	}
	defer file.Close()

	reader := csv.NewReader(file)
	headers, err := reader.Read()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid CSV"})
		return
	}

	headerMap := make(map[string]int)
	for i, h := range headers {
		headerMap[strings.TrimSpace(strings.ToLower(h))] = i
	}

	requiredColumns := append([]string{}, requiredCSVColumns...)
	if h.gstRegistered() {
		requiredColumns = append(requiredColumns, "gst_percent", "hsn_code")
	}
	for _, r := range requiredColumns {
		if _, ok := headerMap[r]; !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Missing required column: " + r})
			return
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	created, failed, errors := 0, 0, []string{}
	for rowNumber := 2; ; rowNumber++ {
		row, readErr := reader.Read()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			failed++
			errors = append(errors, fmt.Sprintf("Row %d: invalid CSV: %v", rowNumber, readErr))
			continue
		}

		getVal := func(col string) string {
			if idx, ok := headerMap[col]; ok && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
			return ""
		}

		name := getVal("name")
		if name == "" {
			failed++
			errors = append(errors, "Row missing name")
			continue
		}

		price := 0
		if p := getVal("price_paise"); p != "" {
			parsed, parseErr := strconv.Atoi(p)
			if parseErr == nil {
				price = parsed
			}
		}
		if price <= 0 {
			failed++
			errors = append(errors, name+": price_paise must be a positive integer")
			continue
		}

		stock, stockErr := parseRequiredNonNegativeInt(getVal("stock"))
		if stockErr != nil {
			failed++
			errors = append(errors, name+": stock must be a non-negative integer")
			continue
		}

		weight := 0
		fmt.Sscanf(getVal("weight"), "%d", &weight)
		lengthCM, widthCM, heightCM := 0, 0, 0
		fmt.Sscanf(getVal("length_cm"), "%d", &lengthCM)
		fmt.Sscanf(getVal("width_cm"), "%d", &widthCM)
		fmt.Sscanf(getVal("height_cm"), "%d", &heightCM)
		if weight <= 0 || lengthCM <= 0 || widthCM <= 0 || heightCM <= 0 {
			failed++
			errors = append(errors, name+": weight and package dimensions must be greater than 0")
			continue
		}
		gstPercent := 0
		fmt.Sscanf(getVal("gst_percent"), "%d", &gstPercent)
		hsnCode := getVal("hsn_code")
		if taxErr := h.validateProductTax(gstPercent, hsnCode); taxErr != nil {
			failed++
			errors = append(errors, name+": "+taxErr.Error())
			continue
		}

		compareAt := 0
		if ca := getVal("compare_at_price_paise"); ca != "" {
			fmt.Sscanf(ca, "%d", &compareAt)
		}

		images := []string{}
		if img := getVal("images"); img != "" {
			for _, u := range strings.Split(img, "|") {
				if t := strings.TrimSpace(u); t != "" {
					images = append(images, t)
				}
			}
		}
		tags := []string{}
		if t := getVal("tags"); t != "" {
			for _, tag := range strings.Split(t, "|") {
				if tt := strings.TrimSpace(tag); tt != "" {
					tags = append(tags, tt)
				}
			}
		}

		sku := getVal("sku")
		if sku == "" {
			sku = generateSKU(getVal("category"), name)
		}

		product := models.Product{
			ID: uuid.New().String(), Name: name, Slug: slugify(name),
			Description: getVal("description"), Category: getVal("category"),
			Price: price, CompareAt: compareAt, SKU: sku,
			Stock: stock, Weight: weight, LengthCM: lengthCM, WidthCM: widthCM, HeightCM: heightCM,
			GSTPercent: gstPercent, HSNCode: hsnCode, Images: images, Tags: tags,
			Thumbnail: getVal("thumbnail"), IsActive: true,
			Variants:  []models.Variant{},
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}

		if _, err := h.db.Collection("products").InsertOne(ctx, product); err != nil {
			failed++
			errors = append(errors, name+": "+err.Error())
		} else {
			created++
		}
	}

	if created > 0 {
		h.invalidateProductCache(ctx)
	}
	c.JSON(http.StatusOK, gin.H{
		"message": fmt.Sprintf("Uploaded %d products, %d failed", created, failed),
		"created": created, "failed": failed, "errors": errors,
	})
}

// ExportCSV — GET /admin/products/export-csv
func (h *Handler) ExportCSV(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cursor, err := h.db.Collection("products").Find(ctx, bson.M{"is_active": true})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed"})
		return
	}
	defer cursor.Close(ctx)

	var products []models.Product
	cursor.All(ctx, &products)

	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", "attachment; filename=products.csv")

	writer := csv.NewWriter(c.Writer)
	writer.Write([]string{"name", "slug", "description", "category", "price_paise", "compare_at_price_paise", "sku", "stock", "weight", "length_cm", "width_cm", "height_cm", "gst_percent", "hsn_code", "tags", "thumbnail", "images"})

	for _, p := range products {
		writer.Write([]string{
			p.Name, p.Slug, p.Description, p.Category,
			fmt.Sprintf("%d", p.Price), fmt.Sprintf("%d", p.CompareAt),
			p.SKU, fmt.Sprintf("%d", p.Stock), fmt.Sprintf("%d", p.Weight),
			fmt.Sprintf("%d", p.LengthCM), fmt.Sprintf("%d", p.WidthCM), fmt.Sprintf("%d", p.HeightCM),
			fmt.Sprintf("%d", p.GSTPercent), p.HSNCode,
			strings.Join(p.Tags, "|"), p.Thumbnail, strings.Join(p.Images, "|"),
		})
	}
	writer.Flush()
}

// AdminList returns the complete catalog, including inactive products. It is
// intentionally separate from the public listing so operations never manages a
// truncated or storefront-filtered view of inventory.
func (h *Handler) AdminList(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filter := bson.M{}
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		filter["name"] = bson.M{"$regex": regexp.QuoteMeta(search), "$options": "i"}
	}

	page, limit := 1, 100
	if raw := c.Query("page"); raw != "" {
		fmt.Sscanf(raw, "%d", &page)
	}
	if raw := c.Query("limit"); raw != "" {
		fmt.Sscanf(raw, "%d", &limit)
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 500 {
		limit = 100
	}

	total, err := h.db.Collection("products").CountDocuments(ctx, filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to count products"})
		return
	}
	opts := options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}).
		SetSkip(int64((page - 1) * limit)).SetLimit(int64(limit))
	cursor, err := h.db.Collection("products").Find(ctx, filter, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch products"})
		return
	}
	defer cursor.Close(ctx)

	products := make([]models.Product, 0)
	if err := cursor.All(ctx, &products); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to decode products"})
		return
	}
	totalPages := int(total) / limit
	if int(total)%limit != 0 {
		totalPages++
	}
	c.JSON(http.StatusOK, gin.H{
		"products": products, "total": total, "page": page,
		"limit": limit, "total_pages": totalPages,
		"gst_registered": h.gstRegistered(),
	})
}

// AdminInventory returns catalog-wide stock KPIs plus a paginated product table.
func (h *Handler) AdminInventory(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	page, limit := 1, 25
	if raw := c.Query("page"); raw != "" {
		fmt.Sscanf(raw, "%d", &page)
	}
	if raw := c.Query("limit"); raw != "" {
		fmt.Sscanf(raw, "%d", &limit)
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 25
	}
	filter := bson.M{}
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		filter["$or"] = []bson.M{
			{"name": bson.M{"$regex": regexp.QuoteMeta(search), "$options": "i"}},
			{"sku": bson.M{"$regex": regexp.QuoteMeta(search), "$options": "i"}},
		}
	}
	total, err := h.db.Collection("products").CountDocuments(ctx, filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Inventory could not be counted"})
		return
	}
	cursor, err := h.db.Collection("products").Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "stock", Value: 1}, {Key: "name", Value: 1}}).SetSkip(int64((page-1)*limit)).SetLimit(int64(limit)))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Inventory could not be loaded"})
		return
	}
	defer cursor.Close(ctx)
	products := make([]models.Product, 0)
	if err := cursor.All(ctx, &products); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Inventory could not be loaded"})
		return
	}
	activeFilter := bson.M{"is_active": true}
	activeProducts, activeErr := h.db.Collection("products").CountDocuments(ctx, activeFilter)
	lowStock, lowErr := h.db.Collection("products").CountDocuments(ctx, bson.M{"is_active": true, "stock": bson.M{"$gt": 0, "$lte": 20}})
	outOfStock, outErr := h.db.Collection("products").CountDocuments(ctx, bson.M{"is_active": true, "stock": bson.M{"$lte": 0}})
	stockCursor, stockErr := h.db.Collection("products").Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: activeFilter}},
		{{Key: "$group", Value: bson.M{"_id": nil, "units": bson.M{"$sum": bson.M{"$ifNull": bson.A{"$stock", 0}}}}}},
	})
	if activeErr != nil || lowErr != nil || outErr != nil || stockErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Inventory summary could not be loaded"})
		return
	}
	defer stockCursor.Close(ctx)
	var stockSummary []struct {
		Units int64 `bson:"units"`
	}
	if err := stockCursor.All(ctx, &stockSummary); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Inventory summary could not be loaded"})
		return
	}
	totalUnits := int64(0)
	if len(stockSummary) > 0 {
		totalUnits = stockSummary[0].Units
	}
	lowCursor, err := h.db.Collection("products").Find(ctx, bson.M{"is_active": true, "stock": bson.M{"$gt": 0, "$lte": 20}}, options.Find().SetSort(bson.D{{Key: "stock", Value: 1}}).SetLimit(10).SetProjection(bson.M{"name": 1, "stock": 1}))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Low-stock products could not be loaded"})
		return
	}
	defer lowCursor.Close(ctx)
	lowProducts := make([]models.Product, 0)
	if err := lowCursor.All(ctx, &lowProducts); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Low-stock products could not be loaded"})
		return
	}
	totalPages := int(total) / limit
	if int(total)%limit != 0 {
		totalPages++
	}
	c.JSON(http.StatusOK, gin.H{
		"products": products, "total": total, "page": page, "total_pages": totalPages,
		"summary":            gin.H{"active_products": activeProducts, "total_units": totalUnits, "low_stock": lowStock, "out_of_stock": outOfStock},
		"low_stock_products": lowProducts,
	})
}
