package auth

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/subtle"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"time"

	"ecom-core-service/internal/config"
	"ecom-core-service/internal/middleware"
	"ecom-core-service/internal/models"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"
	"ecom-core-service/pkg/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var log = logger.New("AUTH", "OTP")
var validPhone = regexp.MustCompile(`^\d{10}$`)
var validOTP = regexp.MustCompile(`^\d{6}$`)

func generateOTP() (string, error) {
	n, err := cryptorand.Int(cryptorand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

type Handler struct {
	db  *mongo.Database
	cfg *config.Config
}

func NewHandler(db *mongo.Database, cfg *config.Config) *Handler {
	return &Handler{db: db, cfg: cfg}
}

func (h *Handler) SendOTP(c *gin.Context) {
	var req struct {
		Phone string `json:"phone" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || !validPhone.MatchString(req.Phone) {
		log.WarnWithCode("SEND", errcodes.EAuthInvalidPhone.Code, "Invalid phone input", "err", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Phone must be exactly 10 digits", "code": errcodes.EAuthInvalidPhone.Code})
		return
	}
	if h.cfg.Environment == "production" && h.cfg.OTPService == "mock" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Phone login is not configured"})
		return
	}

	code, codeErr := generateOTP()
	if codeErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not generate OTP"})
		return
	}
	if h.cfg.OTPService == "mock" {
		code = "123456"
	}

	otp := models.OTP{ID: uuid.New().String(), Phone: req.Phone, Code: code, ExpiresAt: time.Now().Add(5 * time.Minute), CreatedAt: time.Now()}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	h.db.Collection("otps").DeleteMany(ctx, bson.M{"phone": req.Phone})
	if _, err := h.db.Collection("otps").InsertOne(ctx, otp); err != nil {
		log.ErrorWithCode("SEND", errcodes.EAuthOTPStoreFailed.Code, "Failed to store OTP", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": errcodes.EAuthOTPStoreFailed.Message, "code": errcodes.EAuthOTPStoreFailed.Code})
		return
	}

	// Send OTP via notification service
	utils.SendSMS(req.Phone, fmt.Sprintf("Your OTP is: %s", code), "HIGH")
	log.Info("SEND", "OTP sent successfully")

	resp := gin.H{"message": "OTP sent", "phone": req.Phone}
	if h.cfg.Environment == "development" {
		resp["otp"] = code
	}
	c.JSON(http.StatusOK, resp)
}

func (h *Handler) VerifyOTP(c *gin.Context) {
	var req struct {
		Phone string `json:"phone" binding:"required"`
		Code  string `json:"code" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || !validPhone.MatchString(req.Phone) || !validOTP.MatchString(req.Code) {
		log.WarnWithCode("VERIFY", errcodes.EAuthInvalidPhone.Code, "Invalid verify input", "err", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Phone must be 10 digits and OTP must be 6 digits"})
		return
	}
	if h.cfg.Environment == "production" && h.cfg.OTPService == "mock" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Phone login is not configured"})
		return
	}

	log.Debug("VERIFY", "Verifying OTP")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var otp models.OTP
	err := h.db.Collection("otps").FindOne(ctx, bson.M{"phone": req.Phone, "verified": false}, options.FindOne().SetSort(bson.D{{Key: "created_at", Value: -1}})).Decode(&otp)
	if err != nil {
		log.WarnWithCode("VERIFY", errcodes.EAuthOTPInvalid.Code, "OTP not found or already used")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid OTP", "code": errcodes.EAuthOTPInvalid.Code})
		return
	}
	if time.Now().After(otp.ExpiresAt) {
		log.WarnWithCode("VERIFY", errcodes.EAuthOTPInvalid.Code, "OTP expired", "expired_at", otp.ExpiresAt)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "OTP expired", "code": errcodes.EAuthOTPInvalid.Code})
		return
	}
	if otp.Attempts >= 5 || subtle.ConstantTimeCompare([]byte(otp.Code), []byte(req.Code)) != 1 {
		_, _ = h.db.Collection("otps").UpdateOne(ctx, bson.M{"_id": otp.ID, "verified": false}, bson.M{"$inc": bson.M{"attempts": 1}})
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid OTP", "code": errcodes.EAuthOTPInvalid.Code})
		return
	}
	var user models.User
	findErr := h.db.Collection("users").FindOne(ctx, bson.M{"phone": req.Phone}).Decode(&user)
	if findErr == mongo.ErrNoDocuments {
		user = models.User{ID: uuid.New().String(), Phone: req.Phone, CreatedAt: time.Now(), UpdatedAt: time.Now()}
		if _, err := h.db.Collection("users").InsertOne(ctx, user); err != nil {
			log.ErrorWithCode("VERIFY", errcodes.EAuthUserCreateFailed.Code, "Failed to create user", "err", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": errcodes.EAuthUserCreateFailed.Message})
			return
		}
		log.Info("VERIFY", "New user created", "user_id", user.ID)
	}

	token, err := middleware.GenerateToken(user.ID, user.Phone, h.cfg.JWTSecret, user.IsAdmin)
	if err != nil {
		log.ErrorWithCode("VERIFY", errcodes.EAuthTokenGenFailed.Code, "Token generation failed", "user_id", user.ID, "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": errcodes.EAuthTokenGenFailed.Message})
		return
	}

	_, _ = h.db.Collection("otps").UpdateOne(ctx, bson.M{"_id": otp.ID, "verified": false}, bson.M{"$set": bson.M{"verified": true}})
	log.Info("VERIFY", "User authenticated", "user_id", user.ID, "is_admin", user.IsAdmin)
	c.JSON(http.StatusOK, gin.H{"token": token, "user": user})
}
