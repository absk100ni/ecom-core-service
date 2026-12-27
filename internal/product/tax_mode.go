package product

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// ValidateRegisteredCatalog prevents registered checkout from starting while an
// active product lacks the tax identity required to issue an invoice after payment.
func ValidateRegisteredCatalog(ctx context.Context, db *mongo.Database) error {
	invalid, err := db.Collection("products").CountDocuments(ctx, bson.M{
		"is_active": true,
		"$or": []bson.M{
			{"gst_percent": bson.M{"$lte": 0}},
			{"gst_percent": bson.M{"$gt": 100}},
			{"hsn_code": bson.M{"$not": primitive.Regex{Pattern: `^\d{4,8}$`}}},
		},
	})
	if err != nil {
		return fmt.Errorf("validate registered product tax data: %w", err)
	}
	if invalid > 0 {
		return fmt.Errorf("%d active product(s) require a 1-100 GST percentage and 4-8 digit HSN code before checkout can be enabled in registered mode", invalid)
	}
	return nil
}
