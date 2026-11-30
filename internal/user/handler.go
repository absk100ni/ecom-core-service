package user

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"ecom-core-service/internal/models"
	"ecom-core-service/pkg/errcodes"
	"ecom-core-service/pkg/logger"
	"ecom-core-service/pkg/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

var log = logger.New("USER", "PROFILE")
var _ = errcodes.EUsrNotFound
var addressPhone = regexp.MustCompile(`^\d{10}$`)
var addressPincode = regexp.MustCompile(`^[1-9]\d{5}$`)

func validateAddress(addr models.Address) bool {
	return addr.Name != "" && addr.Line1 != "" && addr.City != "" && addr.State != "" &&
		addressPhone.MatchString(addr.Phone) && addressPincode.MatchString(addr.Pincode) &&
		(addr.Email == "" || utils.IsValidEmail(addr.Email))
}

type Handler struct{ db *mongo.Database }

func NewHandler(db *mongo.Database) *Handler { return &Handler{db: db} }

// GetProfile — GET /user
func (h *Handler) GetProfile(c *gin.Context) {
	userID := c.GetString("user_id")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var user models.User
	if err := h.db.Collection("users").FindOne(ctx, bson.M{"_id": userID}).Decode(&user); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	c.JSON(http.StatusOK, user)
}

// UpdateProfile — PUT /user
func (h *Handler) UpdateProfile(c *gin.Context) {
	userID := c.GetString("user_id")
	var req struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid data"})
		return
	}
	if req.Email != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Email is verified and managed by Google; it cannot be changed here"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	set := bson.M{"updated_at": time.Now()}
	if req.Name != "" {
		set["name"] = req.Name
	}

	result, err := h.db.Collection("users").UpdateOne(ctx, bson.M{"_id": userID}, bson.M{"$set": set})
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Profile updated"})
}

// ListAddresses — GET /user/addresses
func (h *Handler) ListAddresses(c *gin.Context) {
	userID := c.GetString("user_id")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var user models.User
	if err := h.db.Collection("users").FindOne(ctx, bson.M{"_id": userID}).Decode(&user); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if user.Addresses == nil {
		user.Addresses = []models.Address{}
	}
	c.JSON(http.StatusOK, gin.H{"addresses": user.Addresses, "total": len(user.Addresses)})
}

func setDefaultAddress(ctx context.Context, db *mongo.Database, userID, addressID string) (bool, error) {
	result, err := db.Collection("users").UpdateOne(ctx,
		bson.M{"_id": userID, "addresses.id": addressID},
		mongo.Pipeline{bson.D{{Key: "$set", Value: bson.M{
			"addresses": bson.M{"$map": bson.M{
				"input": "$addresses", "as": "address",
				"in": bson.M{"$mergeObjects": bson.A{"$$address", bson.M{
					"is_default": bson.M{"$eq": bson.A{"$$address.id", addressID}},
				}}},
			}},
			"updated_at": time.Now(),
		}}}},
	)
	return err == nil && result.MatchedCount == 1, err
}

// AddAddress — POST /user/addresses
func (h *Handler) AddAddress(c *gin.Context) {
	userID := c.GetString("user_id")
	var addr models.Address
	if err := c.ShouldBindJSON(&addr); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid address data"})
		return
	}

	if !validateAddress(addr) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Complete address, 10-digit phone, and valid 6-digit pincode are required"})
		return
	}

	addr.ID = uuid.New().String()
	if addr.Country == "" {
		addr.Country = "India"
	}
	if addr.Label == "" {
		addr.Label = "Home"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Read once for a friendly limit error and to decide whether the first address
	// becomes the default. The subsequent push includes an atomic array-length
	// guard, so concurrent requests cannot exceed three addresses.
	var user models.User
	if err := h.db.Collection("users").FindOne(ctx, bson.M{"_id": userID}).Decode(&user); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if len(user.Addresses) >= 3 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A maximum of 3 saved addresses is allowed"})
		return
	}
	makeDefault := addr.IsDefault || len(user.Addresses) == 0
	addr.IsDefault = false
	result, err := h.db.Collection("users").UpdateOne(ctx,
		bson.M{"_id": userID, "addresses.2": bson.M{"$exists": false}},
		bson.M{"$push": bson.M{"addresses": addr}, "$set": bson.M{"updated_at": time.Now()}},
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Address could not be saved"})
		return
	}
	if result.MatchedCount == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A maximum of 3 saved addresses is allowed"})
		return
	}
	if makeDefault {
		ok, defaultErr := setDefaultAddress(ctx, h.db, userID, addr.ID)
		if defaultErr != nil || !ok {
			_, _ = h.db.Collection("users").UpdateOne(ctx, bson.M{"_id": userID}, bson.M{"$pull": bson.M{"addresses": bson.M{"id": addr.ID}}})
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Address default could not be saved"})
			return
		}
		addr.IsDefault = true
	}

	c.JSON(http.StatusCreated, gin.H{"message": "Address added", "address": addr})
}

// UpdateAddress — PUT /user/addresses/:addressId
func (h *Handler) UpdateAddress(c *gin.Context) {
	userID := c.GetString("user_id")
	addressID := c.Param("addressId")
	var updates map[string]interface{}
	if err := c.ShouldBindJSON(&updates); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid data"})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Validate the merged address, not individual fields in isolation. A partial
	// update such as {"line1":""} must not corrupt an otherwise valid saved
	// address and break checkout later.
	var user models.User
	if err := h.db.Collection("users").FindOne(ctx, bson.M{"_id": userID, "addresses.id": addressID}).Decode(&user); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Address not found"})
		return
	}
	var merged *models.Address
	for index := range user.Addresses {
		if user.Addresses[index].ID == addressID {
			copy := user.Addresses[index]
			merged = &copy
			break
		}
	}
	if merged == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Address not found"})
		return
	}
	assign := func(key string, target *string) {
		if value, ok := updates[key].(string); ok {
			*target = value
		}
	}
	assign("name", &merged.Name)
	assign("label", &merged.Label)
	assign("line1", &merged.Line1)
	assign("line2", &merged.Line2)
	assign("city", &merged.City)
	assign("state", &merged.State)
	assign("pincode", &merged.Pincode)
	assign("country", &merged.Country)
	assign("phone", &merged.Phone)
	assign("email", &merged.Email)
	if !validateAddress(*merged) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Complete address, 10-digit phone, and valid 6-digit pincode are required"})
		return
	}

	set := bson.M{"updated_at": time.Now()}
	fields := []string{"name", "label", "line1", "line2", "city", "state", "pincode", "country", "phone", "email"}
	for _, field := range fields {
		if value, ok := updates[field].(string); ok {
			set["addresses.$."+field] = value
		}
	}
	result, err := h.db.Collection("users").UpdateOne(ctx, bson.M{"_id": userID, "addresses.id": addressID}, bson.M{"$set": set})
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Address not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Address updated"})
}

// DeleteAddress — DELETE /user/addresses/:addressId
func (h *Handler) DeleteAddress(c *gin.Context) {
	userID := c.GetString("user_id")
	addressID := c.Param("addressId")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var user models.User
	if err := h.db.Collection("users").FindOne(ctx, bson.M{"_id": userID, "addresses.id": addressID}).Decode(&user); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Address not found"})
		return
	}
	wasDefault := false
	remainingFirstID := ""
	for _, address := range user.Addresses {
		if address.ID == addressID {
			wasDefault = address.IsDefault
		} else if remainingFirstID == "" {
			remainingFirstID = address.ID
		}
	}
	result, err := h.db.Collection("users").UpdateOne(ctx,
		bson.M{"_id": userID, "addresses.id": addressID},
		bson.M{"$pull": bson.M{"addresses": bson.M{"id": addressID}}, "$set": bson.M{"updated_at": time.Now()}},
	)
	if err != nil || result.MatchedCount == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Address not found"})
		return
	}
	// Keep a usable default after deleting the default address.
	if wasDefault && remainingFirstID != "" {
		_, _ = h.db.Collection("users").UpdateOne(ctx,
			bson.M{"_id": userID, "addresses.id": remainingFirstID},
			bson.M{"$set": bson.M{"addresses.$.is_default": true, "updated_at": time.Now()}},
		)
	}
	c.JSON(http.StatusOK, gin.H{"message": "Address deleted"})
}

// SetDefaultAddress — PUT /user/addresses/:addressId/default
func (h *Handler) SetDefaultAddress(c *gin.Context) {
	userID := c.GetString("user_id")
	addressID := c.Param("addressId")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// One atomic update: the requested address must exist, and every entry gets
	// exactly the correct default bit.
	ok, err := setDefaultAddress(ctx, h.db, userID, addressID)
	if err != nil || !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "Address not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Default address set"})
}
