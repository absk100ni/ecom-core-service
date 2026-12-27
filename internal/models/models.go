package models

import "time"

// ==================== USER ====================
type User struct {
	ID        string    `json:"id" bson:"_id,omitempty"`
	Phone     string    `json:"phone" bson:"phone"`
	Email     string    `json:"email,omitempty" bson:"email,omitempty"`
	Name      string    `json:"name,omitempty" bson:"name,omitempty"`
	Avatar    string    `json:"avatar,omitempty" bson:"avatar,omitempty"`
	GoogleSub string    `json:"google_sub,omitempty" bson:"google_sub,omitempty"`
	IsAdmin   bool      `json:"is_admin" bson:"is_admin"`
	Addresses []Address `json:"addresses,omitempty" bson:"addresses,omitempty"`
	CreatedAt time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time `json:"updated_at" bson:"updated_at"`
}

type OTP struct {
	ID        string    `json:"id" bson:"_id,omitempty"`
	Phone     string    `json:"phone" bson:"phone"`
	Code      string    `json:"code" bson:"code"`
	ExpiresAt time.Time `json:"expires_at" bson:"expires_at"`
	Verified  bool      `json:"verified" bson:"verified"`
	Attempts  int       `json:"-" bson:"attempts"`
	CreatedAt time.Time `json:"created_at" bson:"created_at"`
}

// ==================== PRODUCT ====================
type Product struct {
	ID             string    `json:"id" bson:"_id,omitempty"`
	Name           string    `json:"name" bson:"name" binding:"required"`
	Slug           string    `json:"slug" bson:"slug"`
	Description    string    `json:"description" bson:"description"`
	Category       string    `json:"category" bson:"category" binding:"required"`
	Price          int       `json:"price" bson:"price" binding:"required,gt=0"` // in paise
	CompareAt      int       `json:"compare_at_price,omitempty" bson:"compare_at_price,omitempty"`
	Images         []string  `json:"images" bson:"images"`
	Thumbnail      string    `json:"thumbnail" bson:"thumbnail"`
	Variants       []Variant `json:"variants" bson:"variants"`
	Tags           []string  `json:"tags,omitempty" bson:"tags,omitempty"`
	IsActive       bool      `json:"is_active" bson:"is_active"`
	Stock          int       `json:"stock" bson:"stock" binding:"gte=0"`
	SKU            string    `json:"sku" bson:"sku"`
	Weight         int       `json:"weight,omitempty" bson:"weight,omitempty"` // grams
	LengthCM       int       `json:"length_cm,omitempty" bson:"length_cm,omitempty"`
	WidthCM        int       `json:"width_cm,omitempty" bson:"width_cm,omitempty"`
	HeightCM       int       `json:"height_cm,omitempty" bson:"height_cm,omitempty"`
	AdvancePercent *int      `json:"advance_percent,omitempty" bson:"advance_percent,omitempty"` // 0-100, nil=global default
	GSTPercent     int       `json:"gst_percent,omitempty" bson:"gst_percent,omitempty"`         // 0 when the business is not GST registered
	HSNCode        string    `json:"hsn_code,omitempty" bson:"hsn_code,omitempty"`               // required only in GST mode
	CreatedAt      time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt      time.Time `json:"updated_at" bson:"updated_at"`
	Version        int       `json:"version" bson:"version"`
}

type Variant struct {
	ID    string `json:"id" bson:"id"`
	Name  string `json:"name" bson:"name"`   // e.g. "Size", "Color"
	Value string `json:"value" bson:"value"` // e.g. "XL", "Black"
	Stock int    `json:"stock" bson:"stock"`
	Price int    `json:"price,omitempty" bson:"price,omitempty"` // override price
}

type Category struct {
	ID        string    `json:"id" bson:"_id,omitempty"`
	Name      string    `json:"name" bson:"name" binding:"required"`
	Slug      string    `json:"slug" bson:"slug"`
	ParentID  string    `json:"parent_id,omitempty" bson:"parent_id,omitempty"`
	Level     int       `json:"level" bson:"level"`                   // 1=root, 2=sub, 3=sub-sub (max)
	Path      string    `json:"path,omitempty" bson:"path,omitempty"` // materialized path of ancestor IDs, e.g. "rootID/subID"
	Image     string    `json:"image,omitempty" bson:"image,omitempty"`
	IsActive  bool      `json:"is_active" bson:"is_active"`
	SortOrder int       `json:"sort_order" bson:"sort_order"`
	CreatedAt time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time `json:"updated_at" bson:"updated_at"`
}

// ==================== CART ====================
type Cart struct {
	ID        string     `json:"id" bson:"_id,omitempty"`
	UserID    string     `json:"user_id" bson:"user_id"`
	Items     []CartItem `json:"items" bson:"items"`
	CreatedAt time.Time  `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time  `json:"updated_at" bson:"updated_at"`
	Version   int        `json:"version" bson:"version"`
}

type CartItem struct {
	ProductID      string `json:"product_id" bson:"product_id"`
	VariantID      string `json:"variant_id,omitempty" bson:"variant_id,omitempty"`
	VariantLabel   string `json:"variant_label,omitempty" bson:"variant_label,omitempty"`
	Name           string `json:"name" bson:"name"`
	Price          int    `json:"price" bson:"price"`
	Quantity       int    `json:"quantity" bson:"quantity"`
	Image          string `json:"image,omitempty" bson:"image,omitempty"`
	AdvancePercent *int   `json:"advance_percent,omitempty" bson:"advance_percent,omitempty"`
}

// ==================== ORDER ====================
type Order struct {
	ID                            string      `json:"id" bson:"_id,omitempty"`
	UserID                        string      `json:"user_id" bson:"user_id"`
	OrderNumber                   string      `json:"order_number" bson:"order_number"`
	IdempotencyKey                string      `json:"-" bson:"idempotency_key,omitempty"`
	IdempotencyOwner              string      `json:"-" bson:"idempotency_owner,omitempty"`
	Items                         []OrderItem `json:"items" bson:"items"`
	Subtotal                      int         `json:"subtotal" bson:"subtotal"`
	ShippingCost                  int         `json:"shipping_cost" bson:"shipping_cost"`
	Discount                      int         `json:"discount" bson:"discount"`
	Total                         int         `json:"total" bson:"total"`                                   // in paise
	PaymentPlan                   string      `json:"payment_plan,omitempty" bson:"payment_plan,omitempty"` // "full" or "partial"
	AdvanceAmount                 int         `json:"advance_amount,omitempty" bson:"advance_amount,omitempty"`
	CODAmount                     int         `json:"cod_amount,omitempty" bson:"cod_amount,omitempty"`
	CODCollected                  bool        `json:"cod_collected" bson:"cod_collected"`
	CODRefundAmount               int         `json:"cod_refund_amount,omitempty" bson:"cod_refund_amount,omitempty"`
	CODRefundReference            string      `json:"cod_refund_reference,omitempty" bson:"cod_refund_reference,omitempty"`
	CouponCode                    string      `json:"coupon_code,omitempty" bson:"coupon_code,omitempty"`
	CouponUsed                    bool        `json:"coupon_used" bson:"coupon_used"`         // true if coupon usage was incremented
	CouponReleased                bool        `json:"coupon_released" bson:"coupon_released"` // true if coupon usage was decremented back
	StockReleased                 bool        `json:"stock_released" bson:"stock_released"`   // true if stock was restored on cancel/expire
	Status                        string      `json:"status" bson:"status"`
	PaymentStatus                 string      `json:"payment_status" bson:"payment_status"`
	PaymentMethod                 string      `json:"payment_method,omitempty" bson:"payment_method,omitempty"`
	PaymentID                     string      `json:"payment_id,omitempty" bson:"payment_id,omitempty"`
	PaymentValidationMismatch     bool        `json:"payment_validation_mismatch,omitempty" bson:"payment_validation_mismatch,omitempty"`
	PaymentReconciliationRequired bool        `json:"payment_reconciliation_required,omitempty" bson:"payment_reconciliation_required,omitempty"`
	PaymentReconciliationError    string      `json:"payment_reconciliation_error,omitempty" bson:"payment_reconciliation_error,omitempty"`
	// Operator-visible reconciliation state. These flags are set when a provider
	// outcome is ambiguous and must be cleared through an explicit admin action.
	RefundProcessing                   bool           `json:"refund_processing,omitempty" bson:"refund_processing,omitempty"`
	RefundReconciliationRequired       bool           `json:"refund_reconciliation_required,omitempty" bson:"refund_reconciliation_required,omitempty"`
	RefundReconciliationError          string         `json:"refund_reconciliation_error,omitempty" bson:"refund_reconciliation_error,omitempty"`
	RefundReconciliationID             string         `json:"refund_reconciliation_id,omitempty" bson:"refund_reconciliation_id,omitempty"`
	ShipmentReconciliationRequired     bool           `json:"shipment_reconciliation_required,omitempty" bson:"shipment_reconciliation_required,omitempty"`
	ShipmentReconciliationError        string         `json:"shipment_reconciliation_error,omitempty" bson:"shipment_reconciliation_error,omitempty"`
	ShipmentCancellationBlocked        bool           `json:"shipment_cancellation_blocked,omitempty" bson:"shipment_cancellation_blocked,omitempty"`
	StockReleaseReconciliationRequired bool           `json:"stock_release_reconciliation_required,omitempty" bson:"stock_release_reconciliation_required,omitempty"`
	ShippingAddress                    Address        `json:"shipping_address" bson:"shipping_address"`
	BillingAddress                     Address        `json:"billing_address,omitempty" bson:"billing_address,omitempty"`
	TrackingID                         string         `json:"tracking_id,omitempty" bson:"tracking_id,omitempty"`
	TrackingURL                        string         `json:"tracking_url,omitempty" bson:"tracking_url,omitempty"`
	ShipmentID                         string         `json:"shipment_id,omitempty" bson:"shipment_id,omitempty"`
	ShipmozoOrderID                    string         `json:"shipmozo_order_id,omitempty" bson:"shipmozo_order_id,omitempty"`
	ShipmozoPushStatus                 string         `json:"shipmozo_push_status,omitempty" bson:"shipmozo_push_status,omitempty"`
	IsGuest                            bool           `json:"is_guest" bson:"is_guest"`
	Notes                              string         `json:"notes,omitempty" bson:"notes,omitempty"`
	CancelReason                       string         `json:"cancel_reason,omitempty" bson:"cancel_reason,omitempty"`
	CancelledAt                        *time.Time     `json:"cancelled_at,omitempty" bson:"cancelled_at,omitempty"`
	RefundID                           string         `json:"refund_id,omitempty" bson:"refund_id,omitempty"`
	RefundAmount                       int            `json:"refund_amount,omitempty" bson:"refund_amount,omitempty"`
	RefundRequestedAmount              int            `json:"refund_requested_amount,omitempty" bson:"refund_requested_amount,omitempty"`
	Refunds                            []RefundRecord `json:"refunds,omitempty" bson:"refunds,omitempty"`
	RefundedAt                         *time.Time     `json:"refunded_at,omitempty" bson:"refunded_at,omitempty"`
	DeliveredAt                        *time.Time     `json:"delivered_at,omitempty" bson:"delivered_at,omitempty"`
	InvoiceNumber                      string         `json:"invoice_number,omitempty" bson:"invoice_number,omitempty"`
	InvoiceDate                        *time.Time     `json:"invoice_date,omitempty" bson:"invoice_date,omitempty"`
	InvoiceGSTRegistered               bool           `json:"invoice_gst_registered,omitempty" bson:"invoice_gst_registered,omitempty"`
	InvoiceGSTModeSet                  bool           `json:"-" bson:"invoice_gst_mode_set,omitempty"`
	InvoiceBusinessLegalName           string         `json:"-" bson:"invoice_business_legal_name,omitempty"`
	InvoiceBusinessAddress             string         `json:"-" bson:"invoice_business_address,omitempty"`
	InvoiceBusinessGSTIN               string         `json:"-" bson:"invoice_business_gstin,omitempty"`
	InvoiceBusinessState               string         `json:"-" bson:"invoice_business_state,omitempty"`
	InvoiceBusinessStateCode           string         `json:"-" bson:"invoice_business_state_code,omitempty"`
	InvoiceShippingGSTPercent          int            `json:"-" bson:"invoice_shipping_gst_percent,omitempty"`
	InvoiceShippingHSNCode             string         `json:"-" bson:"invoice_shipping_hsn_code,omitempty"`
	CreditNotes                        []CreditNote   `json:"credit_notes,omitempty" bson:"credit_notes,omitempty"`
	CreditNoteReconciliationRequired   bool           `json:"credit_note_reconciliation_required,omitempty" bson:"credit_note_reconciliation_required,omitempty"`
	CreditNoteReconciliationRefundID   string         `json:"-" bson:"credit_note_reconciliation_refund_id,omitempty"`
	CreditNoteReconciliationAmount     int            `json:"-" bson:"credit_note_reconciliation_amount,omitempty"`
	ArchivedAt                         *time.Time     `json:"archived_at,omitempty" bson:"archived_at,omitempty"`
	CreatedAt                          time.Time      `json:"created_at" bson:"created_at"`
	UpdatedAt                          time.Time      `json:"updated_at" bson:"updated_at"`
}

type RefundRecord struct {
	RefundID    string    `json:"refund_id" bson:"refund_id"`
	Amount      int       `json:"amount" bson:"amount"`
	ProcessedAt time.Time `json:"processed_at" bson:"processed_at"`
}

type OrderItem struct {
	ProductID    string `json:"product_id" bson:"product_id"`
	VariantID    string `json:"variant_id,omitempty" bson:"variant_id,omitempty"`
	VariantLabel string `json:"variant_label,omitempty" bson:"variant_label,omitempty"`
	Name         string `json:"name" bson:"name"`
	SKU          string `json:"sku" bson:"sku"`
	Price        int    `json:"price" bson:"price"`
	Quantity     int    `json:"quantity" bson:"quantity"`
	Image        string `json:"image,omitempty" bson:"image,omitempty"`
	Weight       int    `json:"weight,omitempty" bson:"weight,omitempty"`
	LengthCM     int    `json:"length_cm,omitempty" bson:"length_cm,omitempty"`
	WidthCM      int    `json:"width_cm,omitempty" bson:"width_cm,omitempty"`
	HeightCM     int    `json:"height_cm,omitempty" bson:"height_cm,omitempty"`
	GSTPercent   int    `json:"gst_percent,omitempty" bson:"gst_percent,omitempty"`
	HSNCode      string `json:"hsn_code,omitempty" bson:"hsn_code,omitempty"`
}

type Address struct {
	ID        string `json:"id,omitempty" bson:"id,omitempty"`
	Label     string `json:"label,omitempty" bson:"label,omitempty"` // Home, Office, etc.
	Name      string `json:"name" bson:"name"`
	Line1     string `json:"line1" bson:"line1"`
	Line2     string `json:"line2,omitempty" bson:"line2,omitempty"`
	City      string `json:"city" bson:"city"`
	State     string `json:"state" bson:"state"`
	Pincode   string `json:"pincode" bson:"pincode"`
	Country   string `json:"country,omitempty" bson:"country,omitempty"`
	Phone     string `json:"phone" bson:"phone"`
	Email     string `json:"email,omitempty" bson:"email,omitempty"`
	IsDefault bool   `json:"is_default,omitempty" bson:"is_default,omitempty"`
}

// ==================== PAYMENT ====================
type Payment struct {
	ID                string    `json:"id" bson:"_id,omitempty"`
	OrderID           string    `json:"order_id" bson:"order_id"`
	UserID            string    `json:"user_id" bson:"user_id"`
	RazorpayOrderID   string    `json:"razorpay_order_id" bson:"razorpay_order_id"`
	RazorpayPaymentID string    `json:"razorpay_payment_id,omitempty" bson:"razorpay_payment_id,omitempty"`
	RazorpaySignature string    `json:"razorpay_signature,omitempty" bson:"razorpay_signature,omitempty"`
	Amount            int       `json:"amount" bson:"amount"`
	Currency          string    `json:"currency" bson:"currency"`
	Method            string    `json:"method,omitempty" bson:"method,omitempty"`
	PaymentSessionID  string    `json:"-" bson:"payment_session_id,omitempty"`
	ClientSecret      string    `json:"-" bson:"client_secret,omitempty"`
	Status            string    `json:"status" bson:"status"`
	CreatedAt         time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt         time.Time `json:"updated_at" bson:"updated_at"`
}

// ==================== SHIPPING ====================
type Shipment struct {
	ID                   string          `json:"id" bson:"_id,omitempty"`
	OrderID              string          `json:"order_id" bson:"order_id"`
	Provider             string          `json:"provider" bson:"provider"`
	ShipmentID           string          `json:"shipment_id" bson:"shipment_id"`
	AWB                  string          `json:"awb,omitempty" bson:"awb,omitempty"`
	CourierName          string          `json:"courier_name,omitempty" bson:"courier_name,omitempty"`
	TrackingURL          string          `json:"tracking_url,omitempty" bson:"tracking_url,omitempty"`
	LabelURL             string          `json:"label_url,omitempty" bson:"label_url,omitempty"`
	Status               string          `json:"status" bson:"status"`
	Events               []TrackingEvent `json:"events,omitempty" bson:"events,omitempty"`
	EstDelivery          string          `json:"est_delivery,omitempty" bson:"est_delivery,omitempty"`
	ProviderStatus       string          `json:"provider_status,omitempty" bson:"provider_status,omitempty"`
	LastTrackingPollAt   *time.Time      `json:"last_tracking_poll_at,omitempty" bson:"last_tracking_poll_at,omitempty"`
	TrackingPollFailures int             `json:"tracking_poll_failures" bson:"tracking_poll_failures"`
	TrackingTerminal     bool            `json:"tracking_terminal" bson:"tracking_terminal"`
	TrackingLeaseUntil   time.Time       `json:"-" bson:"tracking_lease_until,omitempty"`
	Weight               int             `json:"weight" bson:"weight"`
	Length               int             `json:"length" bson:"length"`
	Width                int             `json:"width" bson:"width"`
	Height               int             `json:"height" bson:"height"`
	CreatedAt            time.Time       `json:"created_at" bson:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at" bson:"updated_at"`
}

type TrackingEvent struct {
	Status      string    `json:"status" bson:"status"`
	Description string    `json:"description" bson:"description"`
	Timestamp   time.Time `json:"timestamp" bson:"timestamp"`
}

// ==================== ADMIN ====================
type Admin struct {
	ID           string    `json:"id" bson:"_id,omitempty"`
	Email        string    `json:"email" bson:"email"`
	Name         string    `json:"name" bson:"name"`
	PasswordHash string    `json:"-" bson:"password_hash"`
	CreatedAt    time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt    time.Time `json:"updated_at" bson:"updated_at"`
}

// ==================== INVENTORY ====================
type InventoryItem struct {
	ID        string    `json:"id" bson:"_id,omitempty"`
	ProductID string    `json:"product_id" bson:"product_id"`
	VariantID string    `json:"variant_id,omitempty" bson:"variant_id,omitempty"`
	SKU       string    `json:"sku" bson:"sku"`
	Stock     int       `json:"stock" bson:"stock"`
	Reserved  int       `json:"reserved" bson:"reserved"`
	Warehouse string    `json:"warehouse,omitempty" bson:"warehouse,omitempty"`
	UpdatedAt time.Time `json:"updated_at" bson:"updated_at"`
}

// ==================== COUPON ====================
type Coupon struct {
	ID          string     `json:"id" bson:"_id,omitempty"`
	Code        string     `json:"code" bson:"code" binding:"required"`
	Type        string     `json:"type" bson:"type" binding:"required"` // percentage, fixed
	Value       int        `json:"value" bson:"value" binding:"required,gt=0"`
	MinOrder    int        `json:"min_order" bson:"min_order"`
	MaxDiscount int        `json:"max_discount,omitempty" bson:"max_discount,omitempty"`
	UsageLimit  int        `json:"usage_limit" bson:"usage_limit"`
	UsedCount   int        `json:"used_count" bson:"used_count"`
	IsActive    bool       `json:"is_active" bson:"is_active"`
	Description string     `json:"description,omitempty" bson:"description,omitempty"`
	ExpiresAt   time.Time  `json:"expires_at" bson:"expires_at"`
	DeletedAt   *time.Time `json:"deleted_at,omitempty" bson:"deleted_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at" bson:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at" bson:"updated_at"`
}

// ==================== WISHLIST ====================
type Wishlist struct {
	ID        string         `json:"id" bson:"_id,omitempty"`
	UserID    string         `json:"user_id" bson:"user_id"`
	Items     []WishlistItem `json:"items" bson:"items"`
	CreatedAt time.Time      `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time      `json:"updated_at" bson:"updated_at"`
}

type WishlistItem struct {
	ProductID string    `json:"product_id" bson:"product_id"`
	AddedAt   time.Time `json:"added_at" bson:"added_at"`
}

// ==================== REVIEWS ====================
type Review struct {
	ID         string    `json:"id" bson:"_id,omitempty"`
	ProductID  string    `json:"product_id" bson:"product_id" binding:"required"`
	UserID     string    `json:"user_id" bson:"user_id"`
	UserName   string    `json:"user_name" bson:"user_name"`
	UserPhone  string    `json:"user_phone" bson:"user_phone"`
	OrderID    string    `json:"order_id,omitempty" bson:"order_id,omitempty"`
	Rating     int       `json:"rating" bson:"rating" binding:"required,gte=1,lte=5"`
	Title      string    `json:"title,omitempty" bson:"title,omitempty"`
	Comment    string    `json:"comment,omitempty" bson:"comment,omitempty"`
	Images     []string  `json:"images,omitempty" bson:"images,omitempty"`
	IsVerified bool      `json:"is_verified" bson:"is_verified"` // verified purchase
	IsApproved bool      `json:"is_approved" bson:"is_approved"` // admin moderation
	CreatedAt  time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt  time.Time `json:"updated_at" bson:"updated_at"`
}

// ==================== UPLOAD ====================
type UploadResponse struct {
	UploadURL string `json:"upload_url"`
	PublicURL string `json:"public_url"`
	Key       string `json:"key"`
	ExpiresIn int    `json:"expires_in"`
}

// ==================== INVOICE (fields on Order) ====================
// InvoiceNumber and InvoiceDate are stored on Order (see Order struct additions)

type CreditNote struct {
	Number        string           `json:"number" bson:"number"`
	Date          time.Time        `json:"date" bson:"date"`
	InvoiceNumber string           `json:"invoice_number" bson:"invoice_number"`
	RefundID      string           `json:"refund_id" bson:"refund_id"`
	Amount        int              `json:"amount" bson:"amount"`
	Lines         []CreditNoteLine `json:"lines" bson:"lines"`
}

type CreditNoteLine struct {
	Description  string `json:"description" bson:"description"`
	HSN          string `json:"hsn" bson:"hsn"`
	GSTRate      int    `json:"gst_rate" bson:"gst_rate"`
	TaxableValue int    `json:"taxable_value" bson:"taxable_value"`
	GSTAmount    int    `json:"gst_amount" bson:"gst_amount"`
	LineTotal    int    `json:"line_total" bson:"line_total"`
}

// ==================== RETURN REQUEST ====================
type ReturnRequest struct {
	ID                  string       `json:"id" bson:"_id,omitempty"`
	OrderID             string       `json:"order_id" bson:"order_id"`
	UserID              string       `json:"user_id" bson:"user_id"`
	Items               []ReturnItem `json:"items" bson:"items"`
	Type                string       `json:"type" bson:"type"`     // "return" or "replacement"
	Status              string       `json:"status" bson:"status"` // requested|approved|rejected|completed
	Comment             string       `json:"comment,omitempty" bson:"comment,omitempty"`
	AdminNote           string       `json:"admin_note,omitempty" bson:"admin_note,omitempty"`
	RestockedItems      []ReturnItem `json:"restocked_items,omitempty" bson:"restocked_items,omitempty"`
	InventoryReconciled bool         `json:"inventory_reconciled" bson:"inventory_reconciled"`
	CreatedAt           time.Time    `json:"created_at" bson:"created_at"`
	UpdatedAt           time.Time    `json:"updated_at" bson:"updated_at"`
}

type ReturnItem struct {
	ProductID string `json:"product_id" bson:"product_id"`
	VariantID string `json:"variant_id,omitempty" bson:"variant_id,omitempty"`
	Qty       int    `json:"qty" bson:"qty"`
	Reason    string `json:"reason" bson:"reason"`
}
