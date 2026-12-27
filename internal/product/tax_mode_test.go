package product

import (
	"context"
	"testing"

	"ecom-core-service/internal/models"
)

func TestValidateRegisteredCatalogRejectsOnlyInvalidActiveProducts(t *testing.T) {
	db := productTestDB(t)
	ctx := context.Background()
	if _, err := db.Collection("products").InsertMany(ctx, []interface{}{
		models.Product{ID: "valid", Name: "Valid", IsActive: true, GSTPercent: 18, HSNCode: "9405"},
		models.Product{ID: "inactive", Name: "Inactive", IsActive: false},
	}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRegisteredCatalog(ctx, db); err != nil {
		t.Fatalf("valid active catalog should pass: %v", err)
	}

	if _, err := db.Collection("products").InsertOne(ctx, models.Product{ID: "invalid", Name: "Invalid", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRegisteredCatalog(ctx, db); err == nil {
		t.Fatal("active product without GST and HSN must block registered mode")
	}
}
