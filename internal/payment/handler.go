package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/models"
	"ecom-core-service/internal/notify"
	orderPkg "ecom-core-service/internal/order"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"
	"ecom-core-service/pkg/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var log = logger.New("PAYMENT", "TXN")
var _ = errcodes.EPayCreateFailed

type Handler struct {
	db       *mongo.Database
	cfg      *config.Config
	notifier *notify.Notifier
}

func NewHandler(db *mongo.Database, cfg *config.Config) *Handler { return &Handler{db: db, cfg: cfg} }

// WithNotifier injects the notification service (optional — nil means no notifications).
func (h *Handler) WithNotifier(n *notify.Notifier) *Handler { h.notifier = n; return h }

// providerRejectedError is a definitive 4xx from the payment provider: no
// provider order was created, so the attempt can be retried without a
// reconciliation lock. Timeouts and 5xx responses stay ambiguous.
type providerRejectedError struct {
	provider string
	status   int
	body     string
}

func (e *providerRejectedError) Error() string {
	return fmt.Sprintf("%s rejected order creation (status %d): %s", e.provider, e.status, e.body)
}

func isProviderRejected(err error) bool {
	var rejected *providerRejectedError
	return errors.As(err, &rejected)
}

// ==================== GATEWAY ROUTER ====================

func (h *Handler) activeGateway() string {
	gw := strings.ToLower(strings.TrimSpace(h.cfg.PaymentGateway))
	if h.cfg.Environment == "production" {
		if gw == "razorpay" && h.cfg.RazorpayKeyID != "" && h.cfg.RazorpaySecret != "" {
			return "razorpay"
		}
		log.ErrorWithCode("GATEWAY", errcodes.EPayCreateFailed.Code,
			"Production launch requires configured Razorpay", "configured_gateway", gw)
		return "unconfigured"
	}

	// Development can exercise each sandbox integration explicitly.
	if gw == "stripe" && h.cfg.StripeSecretKey != "" {
		return "stripe"
	}
	if gw == "cashfree" && h.cfg.CashfreeAppID != "" {
		return "cashfree"
	}
	if gw == "razorpay" && h.cfg.RazorpayKeyID != "" {
		return "razorpay"
	}

	// Development only: prefer whichever sandbox credential set is available,
	// otherwise use the explicit mock flow.
	if h.cfg.StripeSecretKey != "" {
		return "stripe"
	}
	if h.cfg.CashfreeAppID != "" {
		return "cashfree"
	}
	if h.cfg.RazorpayKeyID != "" {
		return "razorpay"
	}
	return "mock"
}

// ==================== RAZORPAY ====================

func (h *Handler) createRazorpayOrder(amountPaise int, currency, receipt string) (string, error) {
	// Receipt max 40 chars per Razorpay Orders API.
	if len(receipt) > 40 {
		receipt = receipt[:40]
	}
	payload := map[string]interface{}{
		"amount":   amountPaise, // paise — Orders API minimum is 100 (₹1)
		"currency": currency,
		"receipt":  receipt,
		// NOTE: docs show a `capture` param but the live API rejects it
		// ("extra_field_sent", verified 2026-08-30). Auto-capture must be enabled
		// in Dashboard -> Account & Settings -> Payment Capture instead.
		"notes": map[string]string{"source": "ecom-core-service", "receipt": receipt},
	}
	data, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", "https://api.razorpay.com/v1/orders", bytes.NewBuffer(data))
	if err != nil {
		return "", fmt.Errorf("request error: %w", err)
	}
	req.SetBasicAuth(h.cfg.RazorpayKeyID, h.cfg.RazorpaySecret)
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("razorpay API error: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return "", &providerRejectedError{provider: "razorpay", status: resp.StatusCode, body: string(body)}
	}
	if resp.StatusCode >= 500 {
		return "", fmt.Errorf("razorpay status %d: %s", resp.StatusCode, string(body))
	}
	var result map[string]interface{}
	json.Unmarshal(body, &result)
	orderID, _ := result["id"].(string)
	if orderID == "" {
		return "", fmt.Errorf("no order_id in razorpay response")
	}
	log.Info("RAZORPAY", "Order created", "razorpay_order_id", orderID, "amount", amountPaise)
	return orderID, nil
}

// ==================== CASHFREE ====================

func (h *Handler) cashfreeBaseURL() string {
	if h.cfg.CashfreeEnv == "production" {
		return "https://api.cashfree.com/pg"
	}
	return "https://sandbox.cashfree.com/pg"
}

func (h *Handler) createCashfreeOrder(amountPaise int, currency, orderID, customerPhone, customerName string) (string, string, error) {
	amountRupees := float64(amountPaise) / 100.0

	payload := map[string]interface{}{
		"order_id":       orderID,
		"order_amount":   amountRupees,
		"order_currency": currency,
		"customer_details": map[string]interface{}{
			"customer_id":    "cust_" + orderID[:8],
			"customer_phone": customerPhone,
			"customer_name":  customerName,
		},
		"order_meta": map[string]interface{}{
			"return_url": fmt.Sprintf("%s?order_id=%s", h.cfg.CashfreeReturnURL, orderID),
		},
	}
	data, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", h.cashfreeBaseURL()+"/orders", bytes.NewBuffer(data))
	if err != nil {
		return "", "", fmt.Errorf("request error: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-client-id", h.cfg.CashfreeAppID)
	req.Header.Set("x-client-secret", h.cfg.CashfreeSecret)
	req.Header.Set("x-api-version", "2023-08-01")

	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", "", fmt.Errorf("cashfree API error: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return "", "", &providerRejectedError{provider: "cashfree", status: resp.StatusCode, body: string(body)}
	}
	if resp.StatusCode >= 500 {
		return "", "", fmt.Errorf("cashfree status %d: %s", resp.StatusCode, string(body))
	}

	var result map[string]interface{}
	json.Unmarshal(body, &result)

	cfOrderID, _ := result["cf_order_id"].(float64)
	paySessionID, _ := result["payment_session_id"].(string)
	if paySessionID == "" {
		return "", "", fmt.Errorf("no payment_session_id in cashfree response")
	}

	log.Info("CASHFREE", "Order created", "cf_order_id", cfOrderID, "payment_session_id", paySessionID[:20]+"...", "amount", amountRupees)
	return fmt.Sprintf("%.0f", cfOrderID), paySessionID, nil
}

func (h *Handler) verifyCashfreePayment(orderID string) (cashfreeOrderEvidence, error) {
	req, err := http.NewRequest("GET", h.cashfreeBaseURL()+"/orders/"+orderID, nil)
	if err != nil {
		return cashfreeOrderEvidence{}, err
	}
	req.Header.Set("x-client-id", h.cfg.CashfreeAppID)
	req.Header.Set("x-client-secret", h.cfg.CashfreeSecret)
	req.Header.Set("x-api-version", "2023-08-01")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return cashfreeOrderEvidence{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return cashfreeOrderEvidence{}, fmt.Errorf("cashfree verification status %d: %s", resp.StatusCode, string(body))
	}
	result, err := decodeCashfreeOrderEvidence(body)
	if err != nil {
		return cashfreeOrderEvidence{}, fmt.Errorf("cashfree verification decode: %w", err)
	}
	return result, nil
}

// ==================== HANDLERS ====================

// Create — POST /payment/create
func (h *Handler) Create(c *gin.Context) {
	userID := c.GetString("user_id")
	var req struct {
		OrderID string `json:"order_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "order_id required"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": req.OrderID, "user_id": userID}).Decode(&order); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}

	// P0-3: Reject payment for cancelled/expired/abandoned orders.
	// (Verify deliberately still accepts abandoned — late-payment resurrection path.)
	if order.Status == "cancelled" || order.Status == "expired" || order.Status == "abandoned" {
		c.JSON(http.StatusConflict, gin.H{
			"error": fmt.Sprintf("Cannot create payment for %s order", order.Status),
			"code":  errcodes.EOrdExpired.Code,
		})
		return
	}

	if order.PaymentStatus == "paid" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Already paid"})
		return
	}

	// P0-1: Lazy expiry check — expire the order if TTL exceeded
	ttlMinutes := 30
	if h.cfg != nil && h.cfg.PendingOrderTTLMinutes > 0 {
		ttlMinutes = h.cfg.PendingOrderTTLMinutes
	}
	if order.Status == "placed" && order.PaymentStatus == "pending" {
		ttl := time.Duration(ttlMinutes) * time.Minute
		if time.Since(order.CreatedAt) > ttl {
			// Expire inline
			orderPkg.ExpireOrder(ctx, h.db, &order)
			c.JSON(http.StatusConflict, gin.H{
				"error": "Order has expired due to pending payment timeout",
				"code":  errcodes.EOrdExpired.Code,
			})
			return
		}
	}

	// For partial payment, charge only the advance_amount
	chargeAmount := order.Total
	if order.PaymentPlan == "partial" {
		if order.AdvanceAmount <= 0 {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "Partial-payment order has no valid online advance", "code": errcodes.EPartCODDisabled.Code})
			return
		}
		chargeAmount = order.AdvanceAmount
	}

	gateway := h.activeGateway()
	if gateway == "unconfigured" {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "Payment gateway is not configured",
			"code":  errcodes.EPayCreateFailed.Code,
		})
		return
	}

	// Reuse the active payment attempt for this order. Retrying checkout must not
	// create several independently payable gateway orders for one store order.
	var existing models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{
		"order_id": order.ID, "user_id": userID, "status": bson.M{"$in": []string{"created", "failed"}},
		"$or": []bson.M{{"method": gateway}, {"method": bson.M{"$exists": false}}},
	}).Decode(&existing); err == nil {
		response := gin.H{
			"payment_id": existing.ID, "gateway": gateway, "amount": existing.Amount,
			"currency": existing.Currency, "order_id": order.ID, "order_number": order.OrderNumber,
		}
		switch gateway {
		case "razorpay":
			response["razorpay_order_id"] = existing.RazorpayOrderID
			response["razorpay_key_id"] = h.cfg.RazorpayKeyID
		case "cashfree":
			response["cf_order_id"] = existing.RazorpayOrderID
			response["payment_session_id"] = existing.PaymentSessionID
			response["cashfree_app_id"] = h.cfg.CashfreeAppID
			response["cashfree_env"] = h.cfg.CashfreeEnv
		case "stripe":
			response["client_secret"] = existing.ClientSecret
			response["publishable_key"] = h.cfg.StripePublishableKey
		}
		log.Info("CREATE", "Reusing active payment", "payment_id", existing.ID, "order_id", order.ID, "gateway", gateway)
		c.JSON(http.StatusOK, response)
		return
	}

	// A process crash can leave the provider-creation claim behind. Never steal a
	// stale claim because the provider may have accepted the request; convert it
	// into an explicit reconciliation obligation instead.
	lockCutoff := time.Now().Add(-10 * time.Minute)
	staleClaim, _ := h.db.Collection("orders").UpdateOne(ctx, bson.M{
		"_id": order.ID, "payment_creation_lock": true,
		"payment_creation_started_at":     bson.M{"$lt": lockCutoff},
		"payment_reconciliation_required": bson.M{"$ne": true},
	}, bson.M{"$set": bson.M{
		"payment_reconciliation_required": true,
		"payment_reconciliation_error":    "stale payment creation claim; verify Razorpay before retrying",
		"updated_at":                      time.Now(),
	}})
	if staleClaim != nil && staleClaim.ModifiedCount > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "A previous payment attempt requires provider reconciliation", "code": errcodes.EPayCreateFailed.Code})
		return
	}

	// Claim provider-side payment creation before making an external call. This
	// prevents concurrent requests from creating multiple independently payable
	// gateway orders for the same store order.
	claimToken := uuid.NewString()
	claim, claimErr := h.db.Collection("orders").UpdateOne(ctx, bson.M{
		"_id": order.ID, "status": "placed", "payment_status": "pending",
		"payment_creation_lock": bson.M{"$ne": true}, "payment_reconciliation_required": bson.M{"$ne": true},
	}, bson.M{"$set": bson.M{"payment_creation_lock": true, "payment_creation_token": claimToken, "payment_creation_started_at": time.Now()}})
	if claimErr != nil || claim.MatchedCount == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "Payment creation is already in progress or requires reconciliation", "code": errcodes.EPayCreateFailed.Code})
		return
	}
	claimResolved := false
	defer func() {
		if !claimResolved {
			h.db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": order.ID, "payment_creation_token": claimToken}, bson.M{"$unset": bson.M{"payment_creation_lock": "", "payment_creation_token": "", "payment_creation_started_at": ""}})
		}
	}()
	markAmbiguous := func(providerErr error) {
		if isProviderRejected(providerErr) {
			// The provider answered with a definitive rejection: nothing was created
			// on its side, so release the claim and let the customer retry.
			log.Warn("CREATE", "Provider rejected payment creation; claim released", "order_id", order.ID, "err", providerErr.Error())
			return
		}
		claimResolved = true
		h.db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": order.ID, "payment_creation_token": claimToken}, bson.M{"$set": bson.M{"payment_reconciliation_required": true, "payment_reconciliation_error": providerErr.Error(), "updated_at": time.Now()}})
	}
	completeClaim := func() {
		claimResolved = true
		h.db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": order.ID, "payment_creation_token": claimToken}, bson.M{"$unset": bson.M{"payment_creation_lock": "", "payment_creation_token": "", "payment_creation_started_at": ""}})
	}

	log.Info("CREATE", "Creating payment", "gateway", gateway, "order_id", req.OrderID, "charge_amount", chargeAmount, "total", order.Total)

	var gatewayOrderID, paymentSessionID, gatewayKeyID, stripeClientSecret, stripePaymentIntentID string

	switch gateway {
	case "stripe":
		paymentID := uuid.New().String()
		pi, err := h.CreatePaymentIntent(chargeAmount, "INR", req.OrderID, paymentID, order.OrderNumber)
		if err != nil {
			markAmbiguous(err)
			log.Error("CREATE", "Stripe PaymentIntent failed", "err", err.Error())
			c.JSON(http.StatusBadGateway, gin.H{"error": "Payment gateway is temporarily unavailable. Please try again.", "code": errcodes.EPayCreateFailed.Code})
			return
		}
		stripePaymentIntentID = pi.ID
		stripeClientSecret = pi.ClientSecret
		gatewayOrderID = pi.ID

		payment := models.Payment{
			ID: paymentID, OrderID: order.ID, UserID: userID,
			RazorpayOrderID: stripePaymentIntentID, Amount: chargeAmount, Currency: "INR",
			Method: "stripe", ClientSecret: stripeClientSecret,
			Status: "created", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}
		if _, err := h.db.Collection("payments").InsertOne(ctx, payment); err != nil {
			markAmbiguous(err)
			log.Error("CREATE", "Failed to persist Stripe payment attempt", "order_id", order.ID, "err", err)
			c.JSON(http.StatusConflict, gin.H{"error": "A payment attempt already exists. Please retry.", "code": errcodes.EPayCreateFailed.Code})
			return
		}

		completeClaim()
		log.Info("CREATE", "Stripe payment created", "payment_id", paymentID, "pi_id", stripePaymentIntentID)
		c.JSON(http.StatusOK, gin.H{
			"gateway":         "stripe",
			"payment_id":      paymentID,
			"order_id":        order.ID,
			"amount":          chargeAmount,
			"currency":        "inr",
			"client_secret":   stripeClientSecret,
			"publishable_key": h.cfg.StripePublishableKey,
			"order_number":    order.OrderNumber,
		})
		return

	case "razorpay":
		rzpOrderID, err := h.createRazorpayOrder(chargeAmount, "INR", order.OrderNumber)
		if err != nil {
			markAmbiguous(err)
			log.Error("CREATE", "Razorpay order failed", "err", err.Error())
			c.JSON(http.StatusBadGateway, gin.H{"error": "Payment gateway is temporarily unavailable. Please try again.", "code": errcodes.EPayCreateFailed.Code})
			return
		}
		gatewayOrderID = rzpOrderID
		gatewayKeyID = h.cfg.RazorpayKeyID

	case "cashfree":
		cfOrderID, sessionID, err := h.createCashfreeOrder(chargeAmount, "INR", order.ID, order.ShippingAddress.Phone, order.ShippingAddress.Name)
		if err != nil {
			markAmbiguous(err)
			log.Error("CREATE", "Cashfree order failed", "err", err.Error())
			c.JSON(http.StatusBadGateway, gin.H{"error": "Payment gateway is temporarily unavailable. Please try again.", "code": errcodes.EPayCreateFailed.Code})
			return
		}
		gatewayOrderID = cfOrderID
		paymentSessionID = sessionID
		gatewayKeyID = h.cfg.CashfreeAppID

	case "unconfigured":
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "Payment gateway is not configured",
			"code":  errcodes.EPayCreateFailed.Code,
		})
		return

	default: // mock — development only
		gatewayOrderID = "order_mock_" + uuid.New().String()[:16]
		gatewayKeyID = ""
	}

	payment := models.Payment{
		ID: uuid.New().String(), OrderID: order.ID, UserID: userID,
		RazorpayOrderID: gatewayOrderID, Amount: chargeAmount, Currency: "INR",
		Method: gateway, PaymentSessionID: paymentSessionID,
		Status: "created", CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if _, err := h.db.Collection("payments").InsertOne(ctx, payment); err != nil {
		markAmbiguous(err)
		log.Error("CREATE", "Failed to persist payment attempt", "order_id", order.ID, "gateway", gateway, "err", err)
		c.JSON(http.StatusConflict, gin.H{"error": "A payment attempt already exists. Please retry.", "code": errcodes.EPayCreateFailed.Code})
		return
	}

	completeClaim()
	response := gin.H{
		"payment_id":   payment.ID,
		"gateway":      gateway,
		"amount":       chargeAmount,
		"currency":     "INR",
		"order_id":     order.ID,
		"order_number": order.OrderNumber,
	}

	switch gateway {
	case "razorpay":
		response["razorpay_order_id"] = gatewayOrderID
		response["razorpay_key_id"] = gatewayKeyID
	case "cashfree":
		response["cf_order_id"] = gatewayOrderID
		response["payment_session_id"] = paymentSessionID
		response["cashfree_app_id"] = gatewayKeyID
		response["cashfree_env"] = h.cfg.CashfreeEnv
	default:
		response["razorpay_key_id"] = "" // signals dev mode to frontend
		response["razorpay_order_id"] = gatewayOrderID
	}

	log.Info("CREATE", "Payment created", "payment_id", payment.ID, "gateway", gateway, "gateway_order_id", gatewayOrderID)
	c.JSON(http.StatusOK, response)
}

// Verify — POST /payment/verify
func (h *Handler) Verify(c *gin.Context) {
	userID := c.GetString("user_id")
	var req struct {
		// Razorpay fields
		RazorpayOrderID   string `json:"razorpay_order_id"`
		RazorpayPaymentID string `json:"razorpay_payment_id"`
		RazorpaySignature string `json:"razorpay_signature"`
		// Cashfree fields
		CfOrderID string `json:"cf_order_id"`
		OrderID   string `json:"order_id"`
		// Stripe fields
		PaymentIntentID string `json:"payment_intent_id"`
		// Gateway hint
		Gateway string `json:"gateway"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Payment verification data required"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	gateway := req.Gateway
	if gateway == "" {
		gateway = h.activeGateway()
	}

	switch gateway {
	case "stripe":
		h.verifyStripe(c, ctx, userID, req.OrderID, req.PaymentIntentID)
	case "razorpay":
		h.verifyRazorpay(c, ctx, userID, req.RazorpayOrderID, req.RazorpayPaymentID, req.RazorpaySignature)
	case "cashfree":
		h.verifyCashfree(c, ctx, userID, req.OrderID)
	case "mock":
		// Dev-only: trust the client and mark paid. Never allowed in production.
		if h.cfg.Environment == "production" {
			log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Mock gateway verify rejected in production")
			c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown gateway"})
			return
		}
		h.verifyMock(c, ctx, userID, req.OrderID)
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown gateway"})
	}
}

// verifyMock marks the payment paid without gateway checks. Development only.
func (h *Handler) verifyMock(c *gin.Context, ctx context.Context, userID, orderID string) {
	if orderID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "order_id required"})
		return
	}
	var payment models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{"order_id": orderID, "user_id": userID}).Decode(&payment); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Payment not found"})
		return
	}
	// P0-3: Reject verify for cancelled/expired orders
	if rejected := h.rejectIfOrderInvalid(c, ctx, payment.OrderID); rejected {
		return
	}
	firstTransition := h.markPaymentPaid(ctx, payment.ID, payment.OrderID, "mock-"+payment.ID)
	log.Info("VERIFY", "Mock payment verified (dev only)", "payment_id", payment.ID, "order_id", payment.OrderID, "first_transition", firstTransition)
	c.JSON(http.StatusOK, gin.H{"message": "Payment verified (mock)", "order_id": payment.OrderID, "gateway": "mock"})
}

func (h *Handler) verifyRazorpay(c *gin.Context, ctx context.Context, userID, rzpOrderID, rzpPaymentID, rzpSignature string) {
	if rzpOrderID == "" || rzpPaymentID == "" || rzpSignature == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "razorpay_order_id, razorpay_payment_id, razorpay_signature required"})
		return
	}

	var payment models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{"razorpay_order_id": rzpOrderID, "user_id": userID}).Decode(&payment); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Payment not found"})
		return
	}

	if h.cfg.RazorpaySecret == "" {
		// Fail closed in production: skipping signature verification would let
		// anyone mark orders paid. Dev/mock flows use the mock gateway instead.
		if h.cfg.Environment == "production" {
			log.ErrorWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "RAZORPAY_KEY_SECRET not set in production — rejecting verify")
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Payment verification not configured"})
			return
		}
	} else {
		// Per Razorpay docs: sign the order_id from OUR database (not the client
		// callback) and compare timing-safely.
		expected := hmacSHA256(payment.RazorpayOrderID+"|"+rzpPaymentID, h.cfg.RazorpaySecret)
		if !hmac.Equal([]byte(expected), []byte(rzpSignature)) {
			log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Invalid Razorpay signature")
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payment signature", "code": errcodes.EPayVerifyFailed.Code})
			return
		}
	}

	providerPayment, providerErr := h.fetchRazorpayPayment(rzpPaymentID)
	if providerErr != nil {
		log.Error("VERIFY", "Razorpay payment lookup failed", "payment_id", rzpPaymentID, "err", providerErr.Error())
		c.JSON(http.StatusBadGateway, gin.H{"error": "Failed to verify payment with Razorpay"})
		return
	}
	if validationErr := validateProviderPayment(providerPayment, &payment, "captured"); validationErr != nil {
		h.recordPaymentValidationMismatch(&payment, providerPayment, validationErr)
		log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Razorpay payment validation failed", "payment_id", rzpPaymentID, "reason", validationErr.Error())
		c.JSON(http.StatusBadRequest, gin.H{"error": "Payment verification failed", "code": errcodes.EPayVerifyFailed.Code})
		return
	}

	if !h.reconcileCapturedPayment(&payment, rzpPaymentID) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment was captured but durable reconciliation is pending", "code": errcodes.EPayVerifyFailed.Code})
		return
	}
	log.Info("VERIFY", "Razorpay payment verified", "payment_id", payment.ID, "order_id", payment.OrderID)
	h.writePaymentVerificationOutcome(c, &payment, "razorpay")
}

func (h *Handler) verifyCashfree(c *gin.Context, ctx context.Context, userID, orderID string) {
	if orderID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "order_id required for cashfree verification"})
		return
	}

	var payment models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{"order_id": orderID, "user_id": userID}).Decode(&payment); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Payment not found"})
		return
	}

	// Verify amount, currency and captured status with Cashfree before marking paid.
	cashfreeOrder, err := h.verifyCashfreePayment(orderID)
	if err != nil {
		log.Error("VERIFY", "Cashfree verification API failed", "err", err.Error())
		c.JSON(http.StatusBadGateway, gin.H{"error": "Verification failed"})
		return
	}
	evidence := providerPaymentEvidence{Provider: "cashfree", Amount: cashfreeOrder.Amount, Currency: cashfreeOrder.Currency, Status: cashfreeOrder.Status}
	if validationErr := validateProviderPayment(evidence, &payment, "PAID"); validationErr != nil {
		h.recordPaymentValidationMismatch(&payment, evidence, validationErr)
		log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Cashfree payment validation failed", "reason", validationErr.Error(), "order_id", orderID)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Payment verification failed", "code": errcodes.EPayVerifyFailed.Code})
		return
	}

	if !h.reconcileCapturedPayment(&payment, "cf_"+orderID) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment was captured but durable reconciliation is pending", "code": errcodes.EPayVerifyFailed.Code})
		return
	}
	log.Info("VERIFY", "Cashfree payment verified", "payment_id", payment.ID, "order_id", payment.OrderID)
	h.writePaymentVerificationOutcome(c, &payment, "cashfree")
}

// rejectIfOrderInvalid checks if an order is in a terminal state (cancelled/expired)
// and returns a 409 if so. Returns true if the request was rejected.
func (h *Handler) rejectIfOrderInvalid(c *gin.Context, ctx context.Context, orderID string) bool {
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order); err != nil {
		return false // let the caller handle not-found
	}
	if order.Status == "cancelled" || order.Status == "expired" {
		c.JSON(http.StatusConflict, gin.H{
			"error": fmt.Sprintf("Cannot verify payment for %s order", order.Status),
			"code":  errcodes.EOrdExpired.Code,
		})
		return true
	}
	return false
}

func (h *Handler) flagPaymentReconciliation(orderID string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	message := "payment record could not be reconciled"
	if err != nil {
		message = err.Error()
	}
	_, _ = h.db.Collection("orders").UpdateOne(ctx, bson.M{"_id": orderID}, bson.M{"$set": bson.M{
		"payment_reconciliation_required": true, "payment_reconciliation_error": message, "updated_at": time.Now(),
	}})
}

func (h *Handler) reconcileCapturedPayment(payment *models.Payment, gatewayPaymentID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h.markPaymentPaid(ctx, payment.ID, payment.OrderID, gatewayPaymentID)
	return h.paymentOutcomeDurable(ctx, payment.ID, payment.OrderID)
}

func (h *Handler) paymentOutcomeDurable(ctx context.Context, paymentID, orderID string) bool {
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order); err != nil {
		return false
	}
	var payment models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{"_id": paymentID}).Decode(&payment); err != nil {
		return false
	}
	if order.PaymentStatus == "paid" {
		return payment.Status == "paid"
	}
	if order.PaymentStatus == "refund_pending" || order.PaymentStatus == "refunded" {
		return payment.Status == "refund_processing" || payment.Status == "refunded"
	}
	return false
}

func (h *Handler) writePaymentVerificationOutcome(c *gin.Context, payment *models.Payment, gateway string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": payment.OrderID}).Decode(&order); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment was captured but the order could not be loaded", "code": errcodes.EPayVerifyFailed.Code})
		return
	}
	if order.PaymentStatus == "paid" {
		c.JSON(http.StatusOK, gin.H{"message": "Payment verified", "order_id": payment.OrderID, "order_number": order.OrderNumber, "gateway": gateway})
		return
	}
	if order.PaymentStatus == "refund_pending" || order.PaymentStatus == "refunded" || order.RefundRequestedAmount > 0 {
		c.JSON(http.StatusConflict, gin.H{
			"error": "Payment was captured after the order became unavailable. A refund has been initiated or requires reconciliation.",
			"code":  errcodes.EPayVerifyFailed.Code, "order_id": payment.OrderID,
		})
		return
	}
	c.JSON(http.StatusConflict, gin.H{"error": "Payment was captured but order reconciliation is still in progress", "code": errcodes.EPayVerifyFailed.Code, "order_id": payment.OrderID})
}

// refundUnfulfillablePayment claims a captured payment exactly once and either
// refunds it through the provider or records a manual-refund obligation. It is
// used when an expired/cancelled order cannot legally be resurrected.
func (h *Handler) refundUnfulfillablePayment(ctx context.Context, order *models.Order, paymentID, gatewayPaymentID, reason string) {
	var payment models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{"_id": paymentID}).Decode(&payment); err != nil {
		log.Error("LATE_REFUND", "Payment record missing", "order_id", order.ID, "payment_id", paymentID)
		return
	}

	claim, err := h.db.Collection("payments").UpdateOne(ctx,
		bson.M{"_id": paymentID, "status": bson.M{"$in": []string{"created", "failed"}}},
		bson.M{"$set": bson.M{"status": "refund_processing", "razorpay_payment_id": gatewayPaymentID, "updated_at": time.Now()}},
	)
	if err != nil || claim.MatchedCount == 0 {
		return
	}

	refundID := ""
	refundErr := fmt.Errorf("automatic refund is unavailable for this payment provider")
	if strings.HasPrefix(gatewayPaymentID, "pay_") && h.cfg.RazorpayKeyID != "" && h.cfg.RazorpaySecret != "" {
		refundID, refundErr = h.razorpayRefund(gatewayPaymentID, payment.Amount)
	} else if strings.HasPrefix(gatewayPaymentID, "pi_") && h.cfg.StripeSecretKey != "" {
		var refund *StripeRefund
		refund, refundErr = h.CreateStripeRefund(gatewayPaymentID, payment.Amount)
		if refundErr == nil && refund != nil {
			refundID = refund.ID
		}
	}

	now := time.Now()
	if refundErr != nil || refundID == "" {
		if refundErr == nil {
			refundErr = fmt.Errorf("provider returned no refund id")
		}
		_, _ = h.db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": order.ID}, bson.M{"$set": bson.M{
			"payment_status":                 "refund_pending",
			"payment_id":                     gatewayPaymentID,
			"refund_requested_amount":        payment.Amount,
			"cancel_reason":                  reason,
			"refund_processing":              true,
			"refund_reconciliation_required": true,
			"refund_reconciliation_error":    refundErr.Error(),
			"refund_processing_started_at":   now,
			"updated_at":                     now,
		}})
		// Keep the payment claim in refund_processing. A webhook retry cannot issue
		// a second refund until an operator reconciles the provider outcome.
		log.Error("LATE_REFUND", "Captured payment refund outcome is ambiguous; reconciliation required", "order_id", order.ID, "payment_id", gatewayPaymentID, "err", refundErr)
		return
	}

	orderUpdate := bson.M{
		"$set": bson.M{
			"payment_status": "refunded", "payment_id": gatewayPaymentID,
			"refund_requested_amount": 0, "cancel_reason": reason,
			"refund_id": refundID, "refund_amount": payment.Amount,
			"refunded_at": now, "updated_at": now,
		},
		"$push": bson.M{"refunds": bson.M{"refund_id": refundID, "amount": payment.Amount, "processed_at": now}},
	}
	result, updateErr := h.db.Collection("orders").UpdateOne(ctx,
		bson.M{"_id": order.ID, "status": order.Status}, orderUpdate)
	if updateErr != nil || result.MatchedCount == 0 {
		_, _ = h.db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": order.ID}, bson.M{"$set": bson.M{
			"refund_processing": true, "refund_reconciliation_required": true,
			"refund_reconciliation_id": refundID, "updated_at": time.Now(),
		}})
		log.Error("LATE_REFUND", "Payment refund state could not be reconciled to order", "order_id", order.ID, "refund_id", refundID, "err", updateErr)
		return
	}
	_, _ = h.db.Collection("payments").UpdateOne(ctx, bson.M{"_id": paymentID, "status": "refund_processing"}, bson.M{"$set": bson.M{
		"razorpay_payment_id": gatewayPaymentID, "status": "refunded", "updated_at": now,
	}})
}

// markPaymentPaid transitions a payment+order to paid. It is idempotent: the order is
// only updated while its payment_status is still "pending", so webhook retries and
// duplicate verify/webhook deliveries are safe and never regress an already-advanced
// order (e.g. one already "shipped"). Returns true only on the first transition, so
// callers can guard one-time side-effects like confirmation SMS.
//
// Abandoned orders (user dismissed the payment window, but a late UPI approval landed
// anyway): stock/coupon were already released, so they are atomically re-reserved
// first. If stock is gone, the payment is auto-refunded and the order stays dead.
func (h *Handler) markPaymentPaid(ctx context.Context, paymentID, orderID, gatewayPaymentID string) (firstTransition bool) {
	now := time.Now()

	var pre models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&pre); err != nil {
		log.Error("MARK_PAID", "Order not found for captured payment", "order_id", orderID, "payment_id", gatewayPaymentID)
		return false
	}

	if pre.PaymentValidationMismatch {
		log.ErrorWithCode("MARK_PAID", errcodes.EPayVerifyFailed.Code, "Payment is blocked pending amount/currency reconciliation", "order_id", orderID, "payment_id", gatewayPaymentID)
		return false
	}

	if pre.PaymentStatus == "paid" {
		result, updateErr := h.db.Collection("payments").UpdateOne(ctx, bson.M{"_id": paymentID}, bson.M{"$set": bson.M{
			"razorpay_payment_id": gatewayPaymentID, "status": "paid", "updated_at": now,
		}})
		if updateErr != nil || result.MatchedCount == 0 {
			h.flagPaymentReconciliation(orderID, updateErr)
		} else {
			_, _ = h.db.Collection("orders").UpdateOne(ctx, bson.M{"_id": orderID}, bson.M{"$unset": bson.M{"payment_reconciliation_required": "", "payment_reconciliation_error": ""}})
			h.completePaidSideEffects(ctx, orderID, now)
		}
		return false
	}

	// Cancelled orders stay cancelled. A late capture is refunded and never
	// resurrects stock or fulfillment.
	if pre.Status == "cancelled" {
		h.refundUnfulfillablePayment(ctx, &pre, paymentID, gatewayPaymentID, "Late payment received for a cancelled order; refund initiated")
		return false
	}

	// Abandoned and expired orders released stock. Reclaim it atomically before
	// accepting a late capture; otherwise refund the captured payment.
	if pre.Status == "abandoned" || pre.Status == "expired" {
		if !orderPkg.ReclaimStock(ctx, h.db, &pre) {
			log.Warn("MARK_PAID", "Late payment cannot be fulfilled because stock is unavailable", "order_id", orderID, "previous_status", pre.Status)
			h.refundUnfulfillablePayment(ctx, &pre, paymentID, gatewayPaymentID, "Late payment received but stock is no longer available; refund initiated")
			return false
		}
		orderPkg.ReclaimCoupon(ctx, h.db, &pre)
		// Flip the exact terminal state we read back to placed. If another handler
		// changed it, do not continue into confirmation.
		transition, transitionErr := h.db.Collection("orders").UpdateOne(ctx,
			bson.M{"_id": orderID, "status": pre.Status, "payment_status": "pending"},
			bson.M{"$set": bson.M{"status": "placed", "updated_at": now}},
		)
		if transitionErr != nil || transition.MatchedCount == 0 {
			orderPkg.ReleaseStock(ctx, h.db, &pre)
			h.refundUnfulfillablePayment(ctx, &pre, paymentID, gatewayPaymentID, "Late payment could not be reconciled to the order; refund initiated")
			return false
		}
		log.Info("MARK_PAID", "Terminal order resurrected by late payment", "order_id", orderID, "previous_status", pre.Status)
	}

	// Only flip the order if it hasn't already been paid. MatchedCount==0 means a
	// concurrent/duplicate delivery already handled it.
	res, err := h.db.Collection("orders").UpdateOne(ctx,
		bson.M{"_id": orderID, "status": "placed", "payment_status": "pending", "payment_validation_mismatch": bson.M{"$ne": true}},
		bson.M{"$set": bson.M{
			"payment_id": gatewayPaymentID, "payment_status": "paid", "status": "confirmed", "updated_at": now,
		}})
	if err != nil {
		log.ErrorWithCode("MARK_PAID", errcodes.EPayWebhookFailed.Code, "Failed to update order to paid", "order_id", orderID, "err", err)
		return false
	}

	if res.MatchedCount == 0 {
		log.Info("MARK_PAID", "Order was not eligible for payment transition", "order_id", orderID, "status", pre.Status, "payment_status", pre.PaymentStatus)
		return false
	}

	// Keep the payment record in sync after the order transition succeeds. A
	// captured payment is not durably reconciled until both records agree.
	paymentResult, paymentErr := h.db.Collection("payments").UpdateOne(ctx, bson.M{"_id": paymentID}, bson.M{"$set": bson.M{
		"razorpay_payment_id": gatewayPaymentID, "status": "paid", "updated_at": now,
	}})
	if paymentErr != nil || paymentResult.MatchedCount == 0 {
		h.flagPaymentReconciliation(orderID, paymentErr)
		log.Error("MARK_PAID", "Order is paid but payment record reconciliation failed", "order_id", orderID, "payment_id", paymentID, "err", paymentErr)
		return false
	}
	_, _ = h.db.Collection("orders").UpdateOne(ctx, bson.M{"_id": orderID}, bson.M{"$unset": bson.M{"payment_reconciliation_required": "", "payment_reconciliation_error": ""}})

	h.completePaidSideEffects(ctx, orderID, now)
	return true
}

func (h *Handler) completePaidSideEffects(ctx context.Context, orderID string, now time.Time) {
	claim, claimErr := h.db.Collection("orders").UpdateOne(ctx,
		bson.M{"_id": orderID, "payment_side_effects_completed": bson.M{"$ne": true}},
		bson.M{"$set": bson.M{"payment_side_effects_completed": true, "updated_at": now}},
	)
	if claimErr != nil || claim.MatchedCount == 0 {
		return
	}
	var order models.Order
	if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order); err != nil {
		_, _ = h.db.Collection("orders").UpdateOne(context.Background(), bson.M{"_id": orderID}, bson.M{"$unset": bson.M{"payment_side_effects_completed": ""}})
		return
	}
	if order.UserID != "" {
		_, _ = h.db.Collection("carts").UpdateOne(ctx, bson.M{"user_id": order.UserID},
			bson.M{"$set": bson.M{"items": []models.CartItem{}, "updated_at": now}})
	}
	if order.ShippingAddress.Phone != "" {
		utils.SendPaymentConfirmSMS(order.ShippingAddress.Phone, order.OrderNumber, order.Total)
	}
	if h.notifier != nil {
		var user models.User
		if order.UserID != "" {
			_ = h.db.Collection("users").FindOne(ctx, bson.M{"_id": order.UserID}).Decode(&user)
		}
		h.notifier.OrderConfirmed(&order, &user)
	}
}

// razorpayRefund issues a full/partial refund for a captured Razorpay payment.
func (h *Handler) razorpayRefund(razorpayPaymentID string, amountPaise int) (string, error) {
	payload, _ := json.Marshal(map[string]interface{}{"amount": amountPaise})
	req, err := http.NewRequest("POST",
		"https://api.razorpay.com/v1/payments/"+razorpayPaymentID+"/refund", bytes.NewBuffer(payload))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(h.cfg.RazorpayKeyID, h.cfg.RazorpaySecret)
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("razorpay refund API error: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("razorpay refund failed (%d): %s", resp.StatusCode, string(body))
	}
	var out struct {
		ID string `json:"id"`
	}
	json.Unmarshal(body, &out)
	return out.ID, nil
}

func (h *Handler) recordUnmatchedPaymentEvent(provider string, evidence providerPaymentEvidence) error {
	if evidence.PaymentID == "" {
		return fmt.Errorf("unmatched %s event has no payment id", provider)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now()
	_, err := h.db.Collection("unmatched_payment_events").UpdateOne(ctx,
		bson.M{"_id": provider + ":" + evidence.PaymentID},
		bson.M{
			"$setOnInsert": bson.M{"first_seen": now},
			"$set": bson.M{
				"provider": provider, "payment_id": evidence.PaymentID,
				"provider_order_id": evidence.ProviderOrderID, "amount": evidence.Amount,
				"currency": evidence.Currency, "status": evidence.Status,
				"resolved": false, "last_seen": now,
			},
			"$inc": bson.M{"occurrences": 1},
		}, options.Update().SetUpsert(true),
	)
	return err
}

func (h *Handler) resolveUnmatchedPaymentEvent(provider, paymentID string) {
	if paymentID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = h.db.Collection("unmatched_payment_events").UpdateOne(ctx,
		bson.M{"_id": provider + ":" + paymentID, "resolved": false},
		bson.M{"$set": bson.M{"resolved": true, "resolved_at": time.Now()}},
	)
}

// Webhook — POST /payment/webhook (no auth — authenticated via gateway signature)
//
// Webhooks are unauthenticated at the network layer, so the gateway HMAC signature
// is the ONLY thing proving the request is genuine. We read the raw body once, verify
// the signature against it, and only then parse and act on it. Never trust an unverified
// webhook — a forged one could mark any order as paid.
func (h *Handler) Webhook(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Failed to read webhook body")
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid body"})
		return
	}

	// Detect gateway: explicit ?gateway= wins, then sniff gateway-specific headers
	// (Stripe sends Stripe-Signature, Cashfree sends x-webhook-signature,
	// Razorpay sends X-Razorpay-Signature), finally fall back to the configured active gateway.
	gateway := c.Query("gateway")
	if gateway == "" {
		switch {
		case c.GetHeader("Stripe-Signature") != "":
			gateway = "stripe"
		case c.GetHeader("x-webhook-signature") != "":
			gateway = "cashfree"
		case c.GetHeader("X-Razorpay-Signature") != "":
			gateway = "razorpay"
		default:
			gateway = h.activeGateway()
		}
	}

	switch gateway {
	case "stripe":
		h.stripeWebhook(c, body)
	case "cashfree":
		h.cashfreeWebhook(c, body)
	default:
		h.razorpayWebhook(c, body)
	}
}

func (h *Handler) stripeWebhook(c *gin.Context, body []byte) {
	sigHeader := c.GetHeader("Stripe-Signature")

	// Fail closed in production if webhook secret is not configured.
	if h.cfg.StripeWebhookSecret == "" {
		if h.cfg.Environment == "production" {
			log.ErrorWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "STRIPE_WEBHOOK_SECRET not set in production — rejecting webhook")
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Webhook not configured"})
			return
		}
		// In development, allow unverified webhooks for testing
		log.Warn("WEBHOOK", "Stripe webhook secret not set — skipping signature verification (dev only)")
	} else {
		if _, err := VerifyStripeWebhookSignature(body, sigHeader, h.cfg.StripeWebhookSecret); err != nil {
			log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Invalid Stripe webhook signature", "err", err.Error(), "ip", c.ClientIP())
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid signature"})
			return
		}
	}

	var event struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	log.Info("WEBHOOK", "Stripe webhook received", "type", event.Type)

	switch event.Type {
	case "payment_intent.succeeded":
		var data struct {
			Object StripePaymentIntent `json:"object"`
		}
		if err := json.Unmarshal(event.Data, &data); err == nil && data.Object.ID != "" {
			orderID := data.Object.Metadata["order_id"]
			paymentID := data.Object.Metadata["payment_id"]
			if orderID != "" {
				evidence := providerPaymentEvidence{Provider: "stripe", PaymentID: data.Object.ID, ProviderOrderID: data.Object.ID, Amount: data.Object.Amount, Currency: data.Object.Currency, Status: data.Object.Status}
				var p models.Payment
				filter := bson.M{"order_id": orderID}
				if paymentID != "" {
					filter["_id"] = paymentID
				}
				if findErr := h.db.Collection("payments").FindOne(ctx, filter).Decode(&p); findErr == nil {
					if validationErr := validateProviderPayment(evidence, &p, "succeeded"); validationErr != nil {
						h.recordPaymentValidationMismatch(&p, evidence, validationErr)
						log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Stripe webhook payment validation failed", "order_id", p.OrderID, "reason", validationErr.Error())
					} else {
						if !h.reconcileCapturedPayment(&p, data.Object.ID) {
							c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment reconciliation failed"})
							return
						}
						h.resolveUnmatchedPaymentEvent("stripe", data.Object.ID)
						log.Info("WEBHOOK", "Stripe payment_intent.succeeded", "order_id", p.OrderID, "pi_id", data.Object.ID)
					}
				} else {
					_ = h.recordUnmatchedPaymentEvent("stripe", evidence)
					c.JSON(http.StatusInternalServerError, gin.H{"error": "Signed payment event is not yet matched locally"})
					return
				}
			}
		}

	case "payment_intent.payment_failed":
		var data struct {
			Object struct {
				ID       string            `json:"id"`
				Metadata map[string]string `json:"metadata"`
			} `json:"object"`
		}
		if err := json.Unmarshal(event.Data, &data); err == nil && data.Object.ID != "" {
			orderID := data.Object.Metadata["order_id"]
			if orderID != "" {
				h.db.Collection("payments").UpdateOne(ctx,
					bson.M{"order_id": orderID, "razorpay_order_id": data.Object.ID, "status": bson.M{"$in": []string{"created", "failed"}}},
					bson.M{"$set": bson.M{"last_failure_at": time.Now(), "updated_at": time.Now()}})
				log.Warn("WEBHOOK", "Stripe payment_intent.payment_failed", "order_id", orderID, "pi_id", data.Object.ID)
			}
		}
	}

	// Return 200 for all event types (including unhandled)
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *Handler) razorpayWebhook(c *gin.Context, body []byte) {
	// Signature verification — required in production. If no secret is configured we
	// only allow it through in development (mock/local testing).
	signature := c.GetHeader("X-Razorpay-Signature")
	if h.cfg.RazorpayWebhookSecret != "" {
		expected := hmacSHA256(string(body), h.cfg.RazorpayWebhookSecret)
		if !hmac.Equal([]byte(expected), []byte(signature)) {
			log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Invalid Razorpay webhook signature", "ip", c.ClientIP())
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid signature"})
			return
		}
	} else if h.cfg.Environment == "production" {
		log.ErrorWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "RAZORPAY_WEBHOOK_SECRET not set in production — rejecting webhook")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Webhook not configured"})
		return
	}

	var payload struct {
		Event   string                 `json:"event"`
		Payload map[string]interface{} `json:"payload"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	log.Info("WEBHOOK", "Razorpay webhook", "event", payload.Event)

	if payload.Event == "payment.captured" {
		if paymentPayload, ok := payload.Payload["payment"].(map[string]interface{}); ok {
			entityBytes, _ := json.Marshal(paymentPayload["entity"])
			var entity struct {
				ID       string `json:"id"`
				OrderID  string `json:"order_id"`
				Amount   int    `json:"amount"`
				Currency string `json:"currency"`
				Status   string `json:"status"`
			}
			if json.Unmarshal(entityBytes, &entity) == nil && entity.OrderID != "" && entity.ID != "" {
				evidence := providerPaymentEvidence{Provider: "razorpay", PaymentID: entity.ID, ProviderOrderID: entity.OrderID, Amount: entity.Amount, Currency: entity.Currency, Status: entity.Status}
				var p models.Payment
				if findErr := h.db.Collection("payments").FindOne(ctx, bson.M{"razorpay_order_id": entity.OrderID}).Decode(&p); findErr == nil {
					if validationErr := validateProviderPayment(evidence, &p, "captured"); validationErr != nil {
						h.recordPaymentValidationMismatch(&p, evidence, validationErr)
						log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Razorpay webhook payment validation failed", "order_id", p.OrderID, "reason", validationErr.Error())
					} else {
						if !h.reconcileCapturedPayment(&p, entity.ID) {
							c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment reconciliation failed"})
							return
						}
						h.resolveUnmatchedPaymentEvent("razorpay", entity.ID)
						log.Info("WEBHOOK", "Razorpay payment captured", "order_id", p.OrderID)
					}
				} else {
					_ = h.recordUnmatchedPaymentEvent("razorpay", evidence)
					c.JSON(http.StatusInternalServerError, gin.H{"error": "Signed payment event is not yet matched locally"})
					return
				}
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *Handler) cashfreeWebhook(c *gin.Context, body []byte) {
	// Cashfree signs base64( HMAC-SHA256( timestamp + rawBody, clientSecret ) ),
	// sent in x-webhook-signature with the timestamp in x-webhook-timestamp.
	signature := c.GetHeader("x-webhook-signature")
	timestamp := c.GetHeader("x-webhook-timestamp")
	if h.cfg.CashfreeSecret != "" {
		expected := hmacSHA256Base64(timestamp+string(body), h.cfg.CashfreeSecret)
		if !hmac.Equal([]byte(expected), []byte(signature)) {
			log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Invalid Cashfree webhook signature", "ip", c.ClientIP())
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid signature"})
			return
		}
	} else if h.cfg.Environment == "production" {
		log.ErrorWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "CASHFREE_SECRET_KEY not set in production — rejecting webhook")
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Webhook not configured"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	eventType, evidenceData, decodeErr := decodeCashfreeWebhookEvidence(body)
	if decodeErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payment evidence"})
		return
	}
	log.Info("WEBHOOK", "Cashfree webhook", "type", eventType)

	if eventType == "PAYMENT_SUCCESS_WEBHOOK" || eventType == "ORDER_PAID" {
		if evidenceData.OrderID != "" {
			eventPaymentID := evidenceData.PaymentID
			if eventPaymentID == "" {
				eventPaymentID = "cf_order_" + evidenceData.OrderID
			}
			evidence := providerPaymentEvidence{Provider: "cashfree", PaymentID: eventPaymentID, ProviderOrderID: evidenceData.OrderID, Amount: evidenceData.Amount, Currency: evidenceData.Currency, Status: evidenceData.Status}
			var p models.Payment
			if findErr := h.db.Collection("payments").FindOne(ctx, bson.M{"order_id": evidenceData.OrderID}).Decode(&p); findErr == nil {
				if validationErr := validateProviderPayment(evidence, &p, "SUCCESS", "PAID"); validationErr != nil {
					h.recordPaymentValidationMismatch(&p, evidence, validationErr)
					log.WarnWithCode("WEBHOOK", errcodes.EPayWebhookFailed.Code, "Cashfree webhook payment validation failed", "order_id", p.OrderID, "reason", validationErr.Error())
				} else {
					gatewayPaymentID := evidenceData.PaymentID
					if gatewayPaymentID == "" {
						gatewayPaymentID = "cf_" + evidenceData.OrderID
					}
					if !h.reconcileCapturedPayment(&p, gatewayPaymentID) {
						c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment reconciliation failed"})
						return
					}
					h.resolveUnmatchedPaymentEvent("cashfree", eventPaymentID)
					log.Info("WEBHOOK", "Cashfree payment confirmed", "order_id", p.OrderID)
				}
			} else {
				_ = h.recordUnmatchedPaymentEvent("cashfree", evidence)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Signed payment event is not yet matched locally"})
				return
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// verifyStripe validates a Stripe PaymentIntent server-side. The client sends the PI id
// and order_id; we retrieve the PI from Stripe and verify status+amount+metadata.
func (h *Handler) verifyStripe(c *gin.Context, ctx context.Context, userID, orderID, paymentIntentID string) {
	if orderID == "" || paymentIntentID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "order_id and payment_intent_id required"})
		return
	}

	var payment models.Payment
	if err := h.db.Collection("payments").FindOne(ctx, bson.M{"order_id": orderID, "user_id": userID}).Decode(&payment); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Payment not found"})
		return
	}

	// Verify the payment_intent_id matches what we stored at create time
	if payment.RazorpayOrderID != paymentIntentID {
		log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Stripe PI mismatch", "stored", payment.RazorpayOrderID, "received", paymentIntentID)
		c.JSON(http.StatusBadRequest, gin.H{"error": "payment_intent_id mismatch", "code": errcodes.EPayVerifyFailed.Code})
		return
	}

	// Retrieve from Stripe and verify
	pi, err := h.RetrievePaymentIntent(paymentIntentID)
	if err != nil {
		log.Error("VERIFY", "Stripe retrieve failed", "err", err.Error())
		c.JSON(http.StatusBadGateway, gin.H{"error": "Failed to verify with Stripe"})
		return
	}

	evidence := providerPaymentEvidence{Provider: "stripe", PaymentID: pi.ID, ProviderOrderID: pi.ID, Amount: pi.Amount, Currency: pi.Currency, Status: pi.Status}
	if validationErr := validateProviderPayment(evidence, &payment, "succeeded"); validationErr != nil {
		h.recordPaymentValidationMismatch(&payment, evidence, validationErr)
		log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Stripe verification failed", "reason", validationErr.Error())
		c.JSON(http.StatusBadRequest, gin.H{"error": "Payment verification failed", "code": errcodes.EPayVerifyFailed.Code})
		return
	}
	if pi.Metadata["order_id"] != orderID {
		validationErr := &paymentValidationError{Kind: "order", Err: fmt.Errorf("Stripe order metadata mismatch")}
		h.recordPaymentValidationMismatch(&payment, evidence, validationErr)
		log.WarnWithCode("VERIFY", errcodes.EPayVerifyFailed.Code, "Stripe verification failed", "reason", validationErr.Error())
		c.JSON(http.StatusBadRequest, gin.H{"error": "Payment verification failed", "code": errcodes.EPayVerifyFailed.Code})
		return
	}

	if !h.reconcileCapturedPayment(&payment, paymentIntentID) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Payment was captured but durable reconciliation is pending", "code": errcodes.EPayVerifyFailed.Code})
		return
	}
	log.Info("VERIFY", "Stripe payment verified", "payment_id", payment.ID, "order_id", payment.OrderID)
	h.writePaymentVerificationOutcome(c, &payment, "stripe")
}

// ==================== UTILS ====================

func hmacSHA256(data, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(data))
	return hex.EncodeToString(h.Sum(nil))
}

// hmacSHA256Base64 computes a base64-encoded HMAC-SHA256 (used for Cashfree webhook verification).
func hmacSHA256Base64(data, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(data))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}
