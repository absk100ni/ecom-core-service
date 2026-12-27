package invoice

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var log = logger.New("INVOICE", "BILLING")

type Handler struct {
	db  *mongo.Database
	cfg *config.Config
}

func NewHandler(db *mongo.Database, cfg *config.Config) *Handler {
	return &Handler{db: db, cfg: cfg}
}

func (h *Handler) gstRegistered() bool {
	return h.cfg != nil && h.cfg.BusinessGSTRegistered
}

func (h *Handler) invoiceIdentityReady(order *models.Order) bool {
	identity := h.sellerIdentityForOrder(order)
	if identity.LegalName == "" || identity.Address == "" || identity.State == "" {
		return false
	}
	return !h.gstRegisteredForOrder(order) || (identity.GSTIN != "" && identity.StateCode != "")
}

func (h *Handler) gstRegisteredForOrder(order *models.Order) bool {
	if order != nil && order.InvoiceNumber != "" {
		if order.InvoiceGSTModeSet {
			return order.InvoiceGSTRegistered
		}
		// Invoices issued before registration-mode snapshots were introduced were
		// GST invoices by construction.
		return true
	}
	return h.gstRegistered()
}

type sellerIdentity struct {
	LegalName, Address, GSTIN, State, StateCode string
}

func (h *Handler) sellerIdentityForOrder(order *models.Order) sellerIdentity {
	if order != nil && order.InvoiceBusinessLegalName != "" {
		return sellerIdentity{
			LegalName: order.InvoiceBusinessLegalName, Address: order.InvoiceBusinessAddress,
			GSTIN: order.InvoiceBusinessGSTIN, State: order.InvoiceBusinessState, StateCode: order.InvoiceBusinessStateCode,
		}
	}
	if h.cfg == nil {
		return sellerIdentity{}
	}
	return sellerIdentity{
		LegalName: h.cfg.BusinessLegalName, Address: h.cfg.BusinessAddress,
		GSTIN: h.cfg.BusinessGSTIN, State: h.cfg.BusinessState, StateCode: h.cfg.BusinessStateCode,
	}
}

func invoiceEligible(order *models.Order) error {
	// Once issued, the original invoice is immutable and remains available
	// after partial/full refunds. Refunds are represented by credit notes.
	if order.InvoiceNumber != "" {
		return nil
	}
	if order.PaymentStatus != "paid" {
		return fmt.Errorf("invoice available only after payment is confirmed")
	}
	if order.PaymentPlan == "partial" && order.CODAmount > 0 && !order.CODCollected {
		return fmt.Errorf("final invoice is available only after the COD balance is collected")
	}
	return nil
}

// GetInvoice serves the invoice HTML for a customer's own order
func (h *Handler) GetInvoice(c *gin.Context) {
	userID := c.GetString("user_id")
	orderID := c.Param("id")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var order models.Order
	err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}
	if order.UserID != userID {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}

	if eligibilityErr := invoiceEligible(&order); eligibilityErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": eligibilityErr.Error(), "code": errcodes.EInvNotReady.Code})
		return
	}

	h.serveInvoice(c, &order)
}

// AdminGetInvoice serves the invoice for admin
func (h *Handler) AdminGetInvoice(c *gin.Context) {
	orderID := c.Param("id")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var order models.Order
	err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}

	if eligibilityErr := invoiceEligible(&order); eligibilityErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": eligibilityErr.Error(), "code": errcodes.EInvNotReady.Code})
		return
	}

	h.serveInvoice(c, &order)
}

func (h *Handler) GetCreditNotes(c *gin.Context) {
	orderID := c.Param("id")
	userID := c.GetString("user_id")
	isAdmin, _ := c.Get("is_admin")
	filter := bson.M{"_id": orderID}
	if isAdmin == nil || !isAdmin.(bool) {
		filter["user_id"] = userID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"credit_notes": 1, "invoice_number": 1})).Decode(&order); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}
	notes := order.CreditNotes
	if notes == nil {
		notes = []models.CreditNote{}
	}
	c.JSON(http.StatusOK, gin.H{"invoice_number": order.InvoiceNumber, "credit_notes": notes})
}

func (h *Handler) GetCreditNote(c *gin.Context) {
	orderID := c.Param("id")
	number := c.Param("number")
	userID := c.GetString("user_id")
	isAdmin, _ := c.Get("is_admin")
	filter := bson.M{"_id": orderID}
	if isAdmin == nil || !isAdmin.(bool) {
		filter["user_id"] = userID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, filter).Decode(&order); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found", "code": errcodes.EOrdNotFound.Code})
		return
	}
	for index := range order.CreditNotes {
		if order.CreditNotes[index].Number == number {
			c.Header("Content-Type", "text/html; charset=utf-8")
			c.String(http.StatusOK, h.renderCreditNoteHTML(&order, &order.CreditNotes[index]))
			return
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "Credit note not found"})
}

func (h *Handler) serveInvoice(c *gin.Context, order *models.Order) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if !h.invoiceIdentityReady(order) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "Business invoice identity is incomplete; invoice cannot be issued", "code": errcodes.EInvNotReady.Code})
		return
	}

	// Validate product tax data before allocating an invoice number.
	productIDs := make([]string, 0, len(order.Items))
	for _, item := range order.Items {
		productIDs = append(productIDs, item.ProductID)
	}
	prodMap := h.fetchProducts(ctx, productIDs)
	lines, lineErr := h.computeInvoiceLines(order, prodMap)
	if lineErr != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": lineErr.Error(), "code": errcodes.EInvNotReady.Code})
		return
	}

	// Assign invoice number if not already set (idempotent)
	if order.InvoiceNumber == "" {
		invNum, invDate, err := h.assignInvoiceNumber(ctx, order)
		if err != nil {
			log.Error("serveInvoice", "Failed to assign invoice number", "order_id", order.ID, "err", err.Error())
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Invoice generation failed", "code": errcodes.EInvGenFailed.Code})
			return
		}
		order.InvoiceNumber = invNum
		order.InvoiceDate = invDate
		order.InvoiceGSTRegistered = h.gstRegistered()
		order.InvoiceGSTModeSet = true
		identity := h.sellerIdentityForOrder(order)
		order.InvoiceBusinessLegalName = identity.LegalName
		order.InvoiceBusinessAddress = identity.Address
		order.InvoiceBusinessGSTIN = identity.GSTIN
		order.InvoiceBusinessState = identity.State
		order.InvoiceBusinessStateCode = identity.StateCode
		order.InvoiceShippingGSTPercent = h.cfg.ShippingGSTPercent
		order.InvoiceShippingHSNCode = h.cfg.ShippingHSNCode
	}

	buyerState := order.ShippingAddress.State
	isIntra := h.isIntraState(buyerState)

	html := h.renderInvoiceHTML(order, lines, isIntra)
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, html)
}

// assignInvoiceNumber atomically generates INV-<FY>-<6digit> and stores it on the order
func (h *Handler) assignInvoiceNumber(ctx context.Context, order *models.Order) (string, *time.Time, error) {
	now := time.Now()
	fy := fiscalYear(now)

	// Atomic increment on counters collection
	var result struct {
		Seq int `bson:"seq"`
	}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)
	err := h.db.Collection("counters").FindOneAndUpdate(ctx,
		bson.M{"_id": fmt.Sprintf("invoice_%s", fy)},
		bson.M{"$inc": bson.M{"seq": 1}},
		opts,
	).Decode(&result)
	if err != nil {
		return "", nil, fmt.Errorf("counter increment failed: %w", err)
	}

	invNum := fmt.Sprintf("INV-%s-%06d", fy, result.Seq)
	invDate := now
	identity := h.sellerIdentityForOrder(order)
	gstRegistered := h.gstRegistered()

	// Store only if no invoice has been assigned. Concurrent callers may consume
	// extra counter values, but exactly one number can win for an order.
	updateResult, err := h.db.Collection("orders").UpdateOne(ctx,
		bson.M{"_id": order.ID, "$or": []bson.M{{"invoice_number": ""}, {"invoice_number": bson.M{"$exists": false}}}},
		bson.M{"$set": bson.M{
			"invoice_number": invNum, "invoice_date": invDate, "updated_at": now,
			"invoice_gst_registered": gstRegistered, "invoice_gst_mode_set": true,
			"invoice_business_legal_name": identity.LegalName, "invoice_business_address": identity.Address,
			"invoice_business_gstin": identity.GSTIN, "invoice_business_state": identity.State,
			"invoice_business_state_code":  identity.StateCode,
			"invoice_shipping_gst_percent": h.cfg.ShippingGSTPercent, "invoice_shipping_hsn_code": h.cfg.ShippingHSNCode,
		}},
	)
	if err != nil {
		return "", nil, fmt.Errorf("order update failed: %w", err)
	}
	if updateResult.MatchedCount == 0 {
		var winner struct {
			InvoiceNumber string     `bson:"invoice_number"`
			InvoiceDate   *time.Time `bson:"invoice_date"`
		}
		if readErr := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": order.ID}).Decode(&winner); readErr != nil {
			return "", nil, fmt.Errorf("invoice assignment lost race and winner could not be read: %w", readErr)
		}
		if winner.InvoiceNumber == "" || winner.InvoiceDate == nil {
			return "", nil, fmt.Errorf("invoice assignment lost race without a completed winner")
		}
		return winner.InvoiceNumber, winner.InvoiceDate, nil
	}

	return invNum, &invDate, nil
}

// IssueCreditNote records the refunded line allocation against an issued
// invoice. GST fields are populated only when the business is registered.
func (h *Handler) IssueCreditNote(ctx context.Context, order *models.Order, refundID string, amount int) error {
	if order.InvoiceNumber == "" {
		return fmt.Errorf("credit note requires an issued invoice")
	}
	if refundID == "" || amount <= 0 || amount > order.Total {
		return fmt.Errorf("invalid credit note refund reference or amount")
	}
	var existing struct {
		CreditNotes []models.CreditNote `bson:"credit_notes"`
	}
	if h.db.Collection("orders").FindOne(ctx, bson.M{"_id": order.ID}, options.FindOne().SetProjection(bson.M{"credit_notes": 1})).Decode(&existing) == nil {
		for _, note := range existing.CreditNotes {
			if note.RefundID == refundID {
				return nil
			}
		}
	}
	productIDs := make([]string, 0, len(order.Items))
	for _, item := range order.Items {
		productIDs = append(productIDs, item.ProductID)
	}
	invoiceLines, err := h.computeInvoiceLines(order, h.fetchProducts(ctx, productIDs))
	if err != nil {
		return err
	}
	allocations := proportionalAllocation(amount, invoiceLines)
	creditLines := make([]models.CreditNoteLine, 0, len(invoiceLines))
	for index, line := range invoiceLines {
		lineTotal := allocations[index]
		if lineTotal == 0 {
			continue
		}
		taxable := lineTotal
		gstAmount := 0
		if h.gstRegisteredForOrder(order) {
			taxable = GSTInclusiveTaxable(lineTotal, line.GSTRate)
			gstAmount = lineTotal - taxable
		}
		creditLines = append(creditLines, models.CreditNoteLine{
			Description: line.Description, HSN: line.HSN, GSTRate: line.GSTRate,
			TaxableValue: taxable, GSTAmount: gstAmount, LineTotal: lineTotal,
		})
	}
	now := time.Now()
	fy := fiscalYear(now)
	var counter struct {
		Seq int `bson:"seq"`
	}
	if err := h.db.Collection("counters").FindOneAndUpdate(ctx,
		bson.M{"_id": fmt.Sprintf("credit_note_%s", fy)}, bson.M{"$inc": bson.M{"seq": 1}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After),
	).Decode(&counter); err != nil {
		return fmt.Errorf("credit note counter: %w", err)
	}
	note := models.CreditNote{
		Number: fmt.Sprintf("CN-%s-%06d", fy, counter.Seq), Date: now,
		InvoiceNumber: order.InvoiceNumber, RefundID: refundID, Amount: amount, Lines: creditLines,
	}
	result, updateErr := h.db.Collection("orders").UpdateOne(ctx,
		bson.M{"_id": order.ID, "invoice_number": order.InvoiceNumber, "credit_notes.refund_id": bson.M{"$ne": refundID}},
		bson.M{"$push": bson.M{"credit_notes": note}, "$set": bson.M{"updated_at": now}},
	)
	if updateErr != nil {
		return updateErr
	}
	if result.MatchedCount == 0 {
		var current struct {
			CreditNotes []models.CreditNote `bson:"credit_notes"`
		}
		if h.db.Collection("orders").FindOne(ctx, bson.M{"_id": order.ID}).Decode(&current) == nil {
			for _, existingNote := range current.CreditNotes {
				if existingNote.RefundID == refundID {
					return nil
				}
			}
		}
		return fmt.Errorf("credit note could not be attached to invoice")
	}
	return nil
}

func proportionalAllocation(amount int, lines []InvoiceLine) []int {
	allocations := make([]int, len(lines))
	total := 0
	for _, line := range lines {
		total += line.LineTotal
	}
	if total <= 0 || amount <= 0 {
		return allocations
	}
	type remainder struct {
		index int
		value int64
	}
	remainders := make([]remainder, len(lines))
	allocated := 0
	for index, line := range lines {
		product := int64(amount) * int64(line.LineTotal)
		allocations[index] = int(product / int64(total))
		allocated += allocations[index]
		remainders[index] = remainder{index: index, value: product % int64(total)}
	}
	sort.SliceStable(remainders, func(i, j int) bool { return remainders[i].value > remainders[j].value })
	for index := 0; index < amount-allocated; index++ {
		allocations[remainders[index].index]++
	}
	return allocations
}

// fiscalYear returns FY string like "2526" for April 2025 – March 2026
func fiscalYear(t time.Time) string {
	year := t.Year()
	if t.Month() < 4 {
		year--
	}
	return fmt.Sprintf("%02d%02d", year%100, (year+1)%100)
}

func (h *Handler) fetchProducts(ctx context.Context, ids []string) map[string]*models.Product {
	m := make(map[string]*models.Product, len(ids))
	if len(ids) == 0 {
		return m
	}
	cursor, err := h.db.Collection("products").Find(ctx, bson.M{"_id": bson.M{"$in": ids}})
	if err != nil {
		return m
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var p models.Product
		if err := cursor.Decode(&p); err == nil {
			m[p.ID] = &p
		}
	}
	return m
}

type InvoiceLine struct {
	Description  string
	SKU          string
	VariantLabel string
	ImageURL     string
	HSN          string
	Qty          int
	UnitPrice    int // paise before line discount
	Discount     int // paise allocated proportionally from order discount
	TaxableValue int // paise
	GSTRate      int // percent
	GSTAmount    int // paise
	LineTotal    int // paise (inclusive, after discount)
}

func (h *Handler) computeInvoiceLines(order *models.Order, prodMap map[string]*models.Product) ([]InvoiceLine, error) {
	if len(order.Items) == 0 {
		return nil, fmt.Errorf("invoice requires at least one order item")
	}
	gstRegistered := h.gstRegisteredForOrder(order)

	grossTotals := make([]int, len(order.Items))
	grossSubtotal := 0
	for i, item := range order.Items {
		if item.Quantity <= 0 || item.Price <= 0 {
			return nil, fmt.Errorf("invalid quantity or price for %s", item.Name)
		}
		grossTotals[i] = item.Price * item.Quantity
		grossSubtotal += grossTotals[i]
	}
	if grossSubtotal != order.Subtotal {
		return nil, fmt.Errorf("invoice subtotal mismatch: items total %d, order subtotal %d", grossSubtotal, order.Subtotal)
	}
	if order.Discount < 0 || order.Discount > grossSubtotal {
		return nil, fmt.Errorf("invoice discount is outside the merchandise subtotal")
	}

	// Allocate the order discount proportionally using the largest-remainder
	// method. This keeps every paise accounted for while avoiding tax on the
	// pre-discount merchandise value.
	discounts := make([]int, len(order.Items))
	type remainder struct {
		index int
		value int64
	}
	remainders := make([]remainder, len(order.Items))
	allocated := 0
	for i, gross := range grossTotals {
		product := int64(order.Discount) * int64(gross)
		discounts[i] = int(product / int64(grossSubtotal))
		allocated += discounts[i]
		remainders[i] = remainder{index: i, value: product % int64(grossSubtotal)}
	}
	sort.SliceStable(remainders, func(i, j int) bool { return remainders[i].value > remainders[j].value })
	for i := 0; i < order.Discount-allocated; i++ {
		discounts[remainders[i].index]++
	}

	lines := make([]InvoiceLine, 0, len(order.Items)+1)
	invoiceTotal := 0
	for i, item := range order.Items {
		rate := 0
		hsn := ""
		imageURL := item.Image
		if imageURL == "" {
			if product, ok := prodMap[item.ProductID]; ok {
				imageURL = product.Thumbnail
			}
		}
		if gstRegistered {
			rate = item.GSTPercent
			hsn = item.HSNCode
			if rate <= 0 || hsn == "" {
				// Backward compatibility for orders created before tax fields were
				// snapshotted. New orders never depend on mutable catalog tax data.
				product, ok := prodMap[item.ProductID]
				if !ok {
					return nil, fmt.Errorf("tax data is unavailable for product %s", item.ProductID)
				}
				rate = product.GSTPercent
				hsn = product.HSNCode
			}
			if rate <= 0 || rate > 100 || hsn == "" {
				return nil, fmt.Errorf("GST rate and HSN code are required for %s", item.Name)
			}
		}
		lineTotal := grossTotals[i] - discounts[i]
		taxable := lineTotal
		gst := 0
		if gstRegistered {
			taxable = GSTInclusiveTaxable(lineTotal, rate)
			gst = lineTotal - taxable
		}
		lines = append(lines, InvoiceLine{
			Description: item.Name, SKU: item.SKU, VariantLabel: item.VariantLabel, ImageURL: imageURL,
			HSN: hsn, Qty: item.Quantity, UnitPrice: item.Price, Discount: discounts[i], TaxableValue: taxable,
			GSTRate: rate, GSTAmount: gst, LineTotal: lineTotal,
		})
		invoiceTotal += lineTotal
	}

	if order.ShippingCost > 0 {
		taxable := order.ShippingCost
		gstRate := 0
		gstAmount := 0
		hsn := ""
		if gstRegistered {
			shippingGSTPercent := 0
			shippingHSNCode := ""
			if order.InvoiceNumber != "" && order.InvoiceGSTModeSet {
				shippingGSTPercent = order.InvoiceShippingGSTPercent
				shippingHSNCode = order.InvoiceShippingHSNCode
			} else if h.cfg != nil {
				shippingGSTPercent = h.cfg.ShippingGSTPercent
				shippingHSNCode = h.cfg.ShippingHSNCode
			}
			if shippingGSTPercent <= 0 || shippingGSTPercent > 100 || shippingHSNCode == "" {
				return nil, fmt.Errorf("shipping GST percentage and HSN/SAC code are required when shipping is charged")
			}
			gstRate = shippingGSTPercent
			hsn = shippingHSNCode
			taxable = GSTInclusiveTaxable(order.ShippingCost, gstRate)
			gstAmount = order.ShippingCost - taxable
		}
		lines = append(lines, InvoiceLine{
			Description: "Shipping", HSN: hsn, Qty: 1,
			UnitPrice: order.ShippingCost, TaxableValue: taxable,
			GSTRate: gstRate, GSTAmount: gstAmount,
			LineTotal: order.ShippingCost,
		})
		invoiceTotal += order.ShippingCost
	}
	if invoiceTotal != order.Total {
		return nil, fmt.Errorf("invoice total mismatch: computed %d, order total %d", invoiceTotal, order.Total)
	}
	return lines, nil
}

// GSTInclusiveTaxable extracts taxable amount from GST-inclusive total
// taxable = round(total * 100 / (100 + rate))
func GSTInclusiveTaxable(totalPaise, ratePercent int) int {
	return int(math.Round(float64(totalPaise) * 100 / float64(100+ratePercent)))
}

func (h *Handler) isIntraState(buyerState string) bool {
	return equalsIgnoreCase(buyerState, h.cfg.BusinessState)
}

func equalsIgnoreCase(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 32
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 32
		}
		if ca != cb {
			return false
		}
	}
	return true
}
