package returns

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var log = logger.New("RETURNS", "REQ")

type Handler struct {
	db  *mongo.Database
	cfg *config.Config
}

func NewHandler(db *mongo.Database, cfg *config.Config) *Handler {
	return &Handler{db: db, cfg: cfg}
}

type returnItemRequest struct {
	ProductID string `json:"product_id" binding:"required"`
	VariantID string `json:"variant_id,omitempty"`
	Qty       int    `json:"qty" binding:"required,gt=0"`
	Reason    string `json:"reason" binding:"required"`
}

type restockItemRequest struct {
	ProductID string `json:"product_id" binding:"required"`
	VariantID string `json:"variant_id,omitempty"`
	Qty       int    `json:"qty" binding:"required,gt=0"`
}

func validateReturnItems(orderItems []models.OrderItem, requested []returnItemRequest, alreadyReturned map[string]int) ([]models.ReturnItem, error) {
	lineKey := func(productID, variantID string) string { return productID + "\x00" + variantID }
	purchasedQty := make(map[string]int, len(orderItems))
	for _, item := range orderItems {
		purchasedQty[lineKey(item.ProductID, item.VariantID)] += item.Quantity
	}
	seen := make(map[string]bool, len(requested))
	items := make([]models.ReturnItem, 0, len(requested))
	for _, item := range requested {
		key := lineKey(item.ProductID, item.VariantID)
		maxQty, exists := purchasedQty[key]
		if !exists {
			return nil, fmt.Errorf("return item or selected variant is not part of this order")
		}
		remainingQty := maxQty - alreadyReturned[key]
		if remainingQty <= 0 {
			return nil, fmt.Errorf("all purchased quantity for product %s has already been returned", item.ProductID)
		}
		if seen[key] {
			return nil, fmt.Errorf("duplicate order line in return request")
		}
		if item.Qty > remainingQty {
			return nil, fmt.Errorf("return quantity for product %s exceeds remaining returnable quantity of %d", item.ProductID, remainingQty)
		}
		seen[key] = true
		items = append(items, models.ReturnItem{ProductID: item.ProductID, VariantID: item.VariantID, Qty: item.Qty, Reason: item.Reason})
	}
	return items, nil
}

func validateRestockItems(returned []models.ReturnItem, requested []restockItemRequest) ([]models.ReturnItem, error) {
	lineKey := func(productID, variantID string) string { return productID + "\x00" + variantID }
	limits := map[string]models.ReturnItem{}
	for _, item := range returned {
		limits[lineKey(item.ProductID, item.VariantID)] = item
	}
	seen := map[string]bool{}
	result := make([]models.ReturnItem, 0, len(requested))
	for _, item := range requested {
		key := lineKey(item.ProductID, item.VariantID)
		returnedItem, ok := limits[key]
		if !ok || seen[key] || item.Qty > returnedItem.Qty {
			return nil, fmt.Errorf("restock quantity must reference a returned order line and cannot exceed the returned quantity")
		}
		seen[key] = true
		result = append(result, models.ReturnItem{ProductID: item.ProductID, VariantID: item.VariantID, Qty: item.Qty, Reason: returnedItem.Reason})
	}
	return result, nil
}

// Create handles POST /api/v1/orders/:id/return
func (h *Handler) Create(c *gin.Context) {
	userID := c.GetString("user_id")
	orderID := c.Param("id")

	var req struct {
		Items   []returnItemRequest `json:"items" binding:"required,min=1"`
		Type    string              `json:"type" binding:"required,oneof=return replacement"`
		Comment string              `json:"comment"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": errcodes.ERtnInvalidData.Code})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Fetch order
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}
	if order.UserID != userID {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}

	// Must be delivered
	if order.Status != "delivered" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Returns allowed only for delivered orders", "code": errcodes.ERtnNotDelivered.Code})
		return
	}

	// Check return window
	windowDays := h.cfg.ReturnWindowDays
	if windowDays == 0 {
		windowDays = 7
	}
	if order.DeliveredAt == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Delivery date not recorded", "code": errcodes.ERtnNotDelivered.Code})
		return
	}
	deadline := order.DeliveredAt.Add(time.Duration(windowDays) * 24 * time.Hour)
	if time.Now().After(deadline) {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Return window of %d days has expired", windowDays), "code": errcodes.ERtnWindowExpired.Code})
		return
	}

	// Check no open request for this order
	count, _ := h.db.Collection("return_requests").CountDocuments(ctx, bson.M{
		"order_id": orderID,
		"status":   bson.M{"$in": []string{"requested", "approved"}},
	})
	if count > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "An open return request already exists for this order", "code": errcodes.ERtnDuplicate.Code})
		return
	}

	// Completed returns consume the original purchased quantity permanently. This
	// prevents repeated return/refund claims after an earlier request is closed.
	lineKey := func(productID, variantID string) string { return productID + "\x00" + variantID }
	alreadyReturned := map[string]int{}
	completedCursor, completedErr := h.db.Collection("return_requests").Find(ctx, bson.M{"order_id": orderID, "status": "completed"}, options.Find().SetProjection(bson.M{"items": 1}))
	if completedErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not verify prior returns", "code": errcodes.ERtnCreateFailed.Code})
		return
	}
	var completed []models.ReturnRequest
	if err := completedCursor.All(ctx, &completed); err != nil {
		completedCursor.Close(ctx)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not read prior returns", "code": errcodes.ERtnCreateFailed.Code})
		return
	}
	completedCursor.Close(ctx)
	for _, prior := range completed {
		for _, item := range prior.Items {
			alreadyReturned[lineKey(item.ProductID, item.VariantID)] += item.Qty
		}
	}

	// Validate every requested line against the immutable order snapshot. Never
	// trust product ids or quantities supplied by the browser.
	items, validationErr := validateReturnItems(order.Items, req.Items, alreadyReturned)
	if validationErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": validationErr.Error(), "code": errcodes.ERtnInvalidData.Code})
		return
	}

	now := time.Now()
	returnReq := models.ReturnRequest{
		ID:        uuid.New().String(),
		OrderID:   orderID,
		UserID:    userID,
		Items:     items,
		Type:      req.Type,
		Status:    "requested",
		Comment:   req.Comment,
		CreatedAt: now,
		UpdatedAt: now,
	}

	if _, err := h.db.Collection("return_requests").InsertOne(ctx, returnReq); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "An open return request already exists for this order", "code": errcodes.ERtnDuplicate.Code})
			return
		}
		log.Error("Create", "Failed to insert return request", "order_id", orderID, "err", err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create return request", "code": errcodes.ERtnCreateFailed.Code})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"return_request": returnReq})
}

// Get handles GET /api/v1/orders/:id/return — customer view
func (h *Handler) Get(c *gin.Context) {
	userID := c.GetString("user_id")
	orderID := c.Param("id")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var rr models.ReturnRequest
	err := h.db.Collection("return_requests").FindOne(ctx, bson.M{"order_id": orderID, "user_id": userID}, options.FindOne().SetSort(bson.D{{Key: "created_at", Value: -1}})).Decode(&rr)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "No return request found", "code": errcodes.ERtnNotFound.Code})
		return
	}
	c.JSON(http.StatusOK, gin.H{"return_request": rr})
}

// AdminList handles GET /api/v1/admin/returns?status=
func (h *Handler) AdminList(c *gin.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	filter := bson.M{}
	if status := c.Query("status"); status != "" {
		filter["status"] = status
	}
	if orderID := strings.TrimSpace(c.Query("order_id")); orderID != "" {
		filter["order_id"] = orderID
	}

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
	total, err := h.db.Collection("return_requests").CountDocuments(ctx, filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to count returns", "code": errcodes.ERtnListFailed.Code})
		return
	}
	opts := options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetSkip(int64((page - 1) * limit)).SetLimit(int64(limit))
	cursor, err := h.db.Collection("return_requests").Find(ctx, filter, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to list returns", "code": errcodes.ERtnListFailed.Code})
		return
	}
	defer cursor.Close(ctx)

	results := make([]models.ReturnRequest, 0)
	if err := cursor.All(ctx, &results); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to decode returns", "code": errcodes.ERtnListFailed.Code})
		return
	}
	orderIDs := make([]string, 0, len(results))
	for _, request := range results {
		orderIDs = append(orderIDs, request.OrderID)
	}
	ordersByID := map[string]models.Order{}
	if len(orderIDs) > 0 {
		orderCursor, orderErr := h.db.Collection("orders").Find(ctx, bson.M{"_id": bson.M{"$in": orderIDs}}, options.Find().SetProjection(bson.M{"order_number": 1, "shipping_address": 1, "items": 1}))
		if orderErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Return order details could not be loaded", "code": errcodes.ERtnListFailed.Code})
			return
		}
		defer orderCursor.Close(ctx)
		var orders []models.Order
		if err := orderCursor.All(ctx, &orders); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Return order details could not be loaded", "code": errcodes.ERtnListFailed.Code})
			return
		}
		for _, order := range orders {
			ordersByID[order.ID] = order
		}
	}
	type adminReturnResponse struct {
		models.ReturnRequest
		OrderNumber  string `json:"order_number,omitempty"`
		CustomerName string `json:"customer_name,omitempty"`
		ItemsSummary string `json:"items_summary,omitempty"`
	}
	response := make([]adminReturnResponse, 0, len(results))
	for _, request := range results {
		row := adminReturnResponse{ReturnRequest: request}
		if order, ok := ordersByID[request.OrderID]; ok {
			row.OrderNumber = order.OrderNumber
			row.CustomerName = order.ShippingAddress.Name
			names := make([]string, 0, len(request.Items))
			for _, requestedItem := range request.Items {
				name := requestedItem.ProductID
				for _, orderItem := range order.Items {
					if orderItem.ProductID == requestedItem.ProductID && orderItem.VariantID == requestedItem.VariantID {
						name = orderItem.Name
						if orderItem.VariantLabel != "" {
							name += " (" + orderItem.VariantLabel + ")"
						}
						break
					}
				}
				names = append(names, fmt.Sprintf("%s × %d", name, requestedItem.Qty))
			}
			row.ItemsSummary = strings.Join(names, ", ")
		}
		response = append(response, row)
	}
	totalPages := int(total) / limit
	if int(total)%limit != 0 {
		totalPages++
	}
	c.JSON(http.StatusOK, gin.H{"return_requests": response, "total": total, "page": page, "total_pages": totalPages})
}

func validReturnTransition(current, next string) bool {
	switch current {
	case "requested":
		return next == "approved" || next == "rejected"
	case "approved":
		return next == "completed"
	default:
		return false
	}
}

// AdminUpdate handles PUT /api/v1/admin/returns/:id
func (h *Handler) AdminUpdate(c *gin.Context) {
	id := c.Param("id")

	var req struct {
		Status       string               `json:"status" binding:"required,oneof=approved rejected completed"`
		AdminNote    string               `json:"admin_note"`
		RestockItems []restockItemRequest `json:"restock_items"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": errcodes.ERtnInvalidData.Code})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var current models.ReturnRequest
	if err := h.db.Collection("return_requests").FindOne(ctx, bson.M{"_id": id}).Decode(&current); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Return request not found", "code": errcodes.ERtnNotFound.Code})
		return
	}
	if !validReturnTransition(current.Status, req.Status) {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("Cannot transition return from '%s' to '%s'", current.Status, req.Status), "code": errcodes.ERtnInvalidData.Code})
		return
	}

	if req.Status == "completed" {
		restocked, validationErr := validateRestockItems(current.Items, req.RestockItems)
		if validationErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": validationErr.Error(), "code": errcodes.ERtnInvalidData.Code})
			return
		}
		if err := h.completeReturn(ctx, &current, restocked, req.AdminNote); err != nil {
			log.Error("AdminUpdate", "Return completion failed", "return_id", id, "err", err.Error())
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Return completion failed without changing inventory", "code": errcodes.ERtnCreateFailed.Code})
			return
		}
		c.Set("audit_reason", req.AdminNote)
		c.JSON(http.StatusOK, gin.H{"message": "Return request updated", "status": req.Status})
		return
	}

	update := bson.M{"$set": bson.M{"status": req.Status, "updated_at": time.Now()}}
	if req.AdminNote != "" {
		update["$set"].(bson.M)["admin_note"] = req.AdminNote
	}

	result, err := h.db.Collection("return_requests").UpdateOne(ctx, bson.M{"_id": id, "status": current.Status}, update)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Return request update failed", "code": errcodes.ERtnCreateFailed.Code})
		return
	}
	if result.MatchedCount == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Return request changed while the update was being processed", "code": errcodes.ERtnInvalidData.Code})
		return
	}

	// Approval records the operational decision only. Refunds are processed from
	// the order screen through the payment provider, and replacements must never
	// enter a refund path implicitly.

	c.Set("audit_reason", req.AdminNote)
	c.JSON(http.StatusOK, gin.H{"message": "Return request updated", "status": req.Status})
}

func (h *Handler) completeReturn(ctx context.Context, current *models.ReturnRequest, restocked []models.ReturnItem, adminNote string) error {
	session, err := h.db.Client().StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	_, err = session.WithTransaction(ctx, func(sc mongo.SessionContext) (interface{}, error) {
		for _, item := range restocked {
			filter := bson.M{"_id": item.ProductID}
			increment := bson.M{"stock": item.Qty, "version": 1}
			updateOptions := options.Update()
			if item.VariantID != "" {
				filter["variants"] = bson.M{"$elemMatch": bson.M{"id": item.VariantID}}
				increment["variants.$[variant].stock"] = item.Qty
				updateOptions.SetArrayFilters(options.ArrayFilters{Filters: []interface{}{bson.M{"variant.id": item.VariantID}}})
			}
			result, updateErr := h.db.Collection("products").UpdateOne(sc, filter, bson.M{"$inc": increment}, updateOptions)
			if updateErr != nil {
				return nil, updateErr
			}
			if result.MatchedCount == 0 {
				return nil, fmt.Errorf("product or variant %s/%s was not found for restock", item.ProductID, item.VariantID)
			}
		}
		set := bson.M{
			"status": "completed", "restocked_items": restocked,
			"inventory_reconciled": true, "updated_at": time.Now(),
		}
		if adminNote != "" {
			set["admin_note"] = adminNote
		}
		result, updateErr := h.db.Collection("return_requests").UpdateOne(sc,
			bson.M{"_id": current.ID, "status": "approved", "inventory_reconciled": bson.M{"$ne": true}},
			bson.M{"$set": set},
		)
		if updateErr != nil {
			return nil, updateErr
		}
		if result.MatchedCount == 0 {
			return nil, fmt.Errorf("return request changed while completing")
		}
		return nil, nil
	})
	// Local development can use standalone MongoDB. Production must retain the
	// all-or-nothing transaction requirement and fail if its topology is unsafe.
	if err != nil && h.cfg.Environment != "production" && returnTransactionUnavailable(err) {
		return h.completeReturnCompensating(ctx, current, restocked, adminNote)
	}
	return err
}

func returnTransactionUnavailable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "transaction numbers are only allowed on a replica set member or mongos") ||
		strings.Contains(message, "transactions are not supported") ||
		strings.Contains(message, "does not support transactions")
}

func (h *Handler) completeReturnCompensating(ctx context.Context, current *models.ReturnRequest, restocked []models.ReturnItem, adminNote string) error {
	claim, err := h.db.Collection("return_requests").UpdateOne(ctx,
		bson.M{"_id": current.ID, "status": "approved", "inventory_reconciled": bson.M{"$ne": true}, "inventory_reconciling": bson.M{"$ne": true}},
		bson.M{"$set": bson.M{"inventory_reconciling": true, "updated_at": time.Now()}},
	)
	if err != nil || claim.MatchedCount == 0 {
		if err != nil {
			return err
		}
		return fmt.Errorf("return request changed while completing")
	}
	restored := make([]models.ReturnItem, 0, len(restocked))
	rollback := func() error {
		var rollbackErr error
		for _, item := range restored {
			filter := bson.M{"_id": item.ProductID}
			increment := bson.M{"stock": -item.Qty, "version": 1}
			updateOptions := options.Update()
			if item.VariantID != "" {
				filter["variants"] = bson.M{"$elemMatch": bson.M{"id": item.VariantID}}
				increment["variants.$[variant].stock"] = -item.Qty
				updateOptions.SetArrayFilters(options.ArrayFilters{Filters: []interface{}{bson.M{"variant.id": item.VariantID}}})
			}
			result, itemErr := h.db.Collection("products").UpdateOne(ctx, filter, bson.M{"$inc": increment}, updateOptions)
			if itemErr != nil || result.MatchedCount == 0 {
				rollbackErr = fmt.Errorf("return restock rollback failed for %s", item.ProductID)
			}
		}
		return rollbackErr
	}
	for _, item := range restocked {
		filter := bson.M{"_id": item.ProductID}
		increment := bson.M{"stock": item.Qty, "version": 1}
		updateOptions := options.Update()
		if item.VariantID != "" {
			filter["variants"] = bson.M{"$elemMatch": bson.M{"id": item.VariantID}}
			increment["variants.$[variant].stock"] = item.Qty
			updateOptions.SetArrayFilters(options.ArrayFilters{Filters: []interface{}{bson.M{"variant.id": item.VariantID}}})
		}
		result, itemErr := h.db.Collection("products").UpdateOne(ctx, filter, bson.M{"$inc": increment}, updateOptions)
		if itemErr != nil || result.MatchedCount == 0 {
			rollbackErr := rollback()
			_, _ = h.db.Collection("return_requests").UpdateOne(ctx, bson.M{"_id": current.ID}, bson.M{"$unset": bson.M{"inventory_reconciling": ""}})
			if rollbackErr != nil {
				return rollbackErr
			}
			if itemErr != nil {
				return itemErr
			}
			return fmt.Errorf("product or variant %s/%s was not found for restock", item.ProductID, item.VariantID)
		}
		restored = append(restored, item)
	}
	set := bson.M{"status": "completed", "restocked_items": restocked, "inventory_reconciled": true, "updated_at": time.Now()}
	if adminNote != "" {
		set["admin_note"] = adminNote
	}
	result, updateErr := h.db.Collection("return_requests").UpdateOne(ctx,
		bson.M{"_id": current.ID, "status": "approved", "inventory_reconciling": true},
		bson.M{"$set": set, "$unset": bson.M{"inventory_reconciling": ""}},
	)
	if updateErr != nil || result.MatchedCount == 0 {
		rollbackErr := rollback()
		_, _ = h.db.Collection("return_requests").UpdateOne(ctx, bson.M{"_id": current.ID}, bson.M{"$unset": bson.M{"inventory_reconciling": ""}})
		if rollbackErr != nil {
			return rollbackErr
		}
		if updateErr != nil {
			return updateErr
		}
		return fmt.Errorf("return request changed while completing")
	}
	return nil
}
