package user

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"ecom-core-service/internal/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func userTestDB(t *testing.T) *mongo.Database {
	t.Helper()
	uri := os.Getenv("OPS_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set OPS_TEST_MONGO_URI for Mongo-backed user tests")
	}
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	db := client.Database("user_handler_" + uuid.NewString())
	t.Cleanup(func() { _ = db.Drop(context.Background()); _ = client.Disconnect(context.Background()) })
	return db
}

func request(t *testing.T, handler *Handler, method, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	withUser := func(c *gin.Context) { c.Set("user_id", "user-1"); c.Next() }
	router.POST("/user/addresses", withUser, handler.AddAddress)
	router.PUT("/user/addresses/:addressId", withUser, handler.UpdateAddress)
	router.DELETE("/user/addresses/:addressId", withUser, handler.DeleteAddress)
	router.PUT("/user/addresses/:addressId/default", withUser, handler.SetDefaultAddress)
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, path, bytes.NewReader(data)))
	return recorder
}

func seedAddresses(t *testing.T, db *mongo.Database) {
	t.Helper()
	_, err := db.Collection("users").InsertOne(context.Background(), models.User{
		ID: "user-1", Email: "customer@example.com", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Addresses: []models.Address{
			{ID: "home", Name: "Customer", Line1: "1 Home Road", City: "Faridabad", State: "Haryana", Pincode: "121003", Phone: "9999999999", IsDefault: true},
			{ID: "office", Name: "Customer", Line1: "2 Office Road", City: "Gurugram", State: "Haryana", Pincode: "122001", Phone: "8888888888"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readUser(t *testing.T, db *mongo.Database) models.User {
	t.Helper()
	var user models.User
	if err := db.Collection("users").FindOne(context.Background(), bson.M{"_id": "user-1"}).Decode(&user); err != nil {
		t.Fatal(err)
	}
	return user
}

func TestSetDefaultAddressIsAtomicAndRequiresExistingID(t *testing.T) {
	db := userTestDB(t)
	seedAddresses(t, db)
	handler := NewHandler(db)

	missing := request(t, handler, http.MethodPut, "/user/addresses/missing/default", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing address returned %d, want 404", missing.Code)
	}
	user := readUser(t, db)
	if !user.Addresses[0].IsDefault || user.Addresses[1].IsDefault {
		t.Fatalf("missing-id request changed defaults: %+v", user.Addresses)
	}

	valid := request(t, handler, http.MethodPut, "/user/addresses/office/default", nil)
	if valid.Code != http.StatusOK {
		t.Fatalf("valid default update returned %d: %s", valid.Code, valid.Body.String())
	}
	user = readUser(t, db)
	if user.Addresses[0].IsDefault || !user.Addresses[1].IsDefault {
		t.Fatalf("default bits are wrong: %+v", user.Addresses)
	}
}

func TestUpdateAddressValidatesMergedAddress(t *testing.T) {
	db := userTestDB(t)
	seedAddresses(t, db)
	handler := NewHandler(db)

	invalid := request(t, handler, http.MethodPut, "/user/addresses/home", map[string]interface{}{"line1": ""})
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("empty required field returned %d, want 400", invalid.Code)
	}
	user := readUser(t, db)
	if user.Addresses[0].Line1 != "1 Home Road" {
		t.Fatalf("invalid update corrupted address: %+v", user.Addresses[0])
	}

	invalidEmail := request(t, handler, http.MethodPut, "/user/addresses/home", map[string]interface{}{"email": "not-an-email"})
	if invalidEmail.Code != http.StatusBadRequest {
		t.Fatalf("invalid email returned %d, want 400", invalidEmail.Code)
	}

	valid := request(t, handler, http.MethodPut, "/user/addresses/home", map[string]interface{}{"line2": "Near market", "phone": "7777777777", "email": "customer@example.com"})
	if valid.Code != http.StatusOK {
		t.Fatalf("valid partial update returned %d: %s", valid.Code, valid.Body.String())
	}
	user = readUser(t, db)
	if user.Addresses[0].Line2 != "Near market" || user.Addresses[0].Phone != "7777777777" || user.Addresses[0].Email != "customer@example.com" {
		t.Fatalf("valid fields were not updated: %+v", user.Addresses[0])
	}
}

func TestDeleteAddressRequiresExistingIDAndPromotesDefault(t *testing.T) {
	db := userTestDB(t)
	seedAddresses(t, db)
	handler := NewHandler(db)

	missing := request(t, handler, http.MethodDelete, "/user/addresses/missing", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing delete returned %d, want 404", missing.Code)
	}
	if len(readUser(t, db).Addresses) != 2 {
		t.Fatal("missing delete removed an address")
	}

	deleted := request(t, handler, http.MethodDelete, "/user/addresses/home", nil)
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete returned %d: %s", deleted.Code, deleted.Body.String())
	}
	user := readUser(t, db)
	if len(user.Addresses) != 1 || user.Addresses[0].ID != "office" || !user.Addresses[0].IsDefault {
		t.Fatalf("remaining address was not promoted: %+v", user.Addresses)
	}
}

func TestAddAddressEnforcesMaximumThree(t *testing.T) {
	db := userTestDB(t)
	seedAddresses(t, db)
	handler := NewHandler(db)
	third := map[string]interface{}{"name": "Warehouse", "label": "Other", "line1": "3 Warehouse Road", "city": "Delhi", "state": "Delhi", "pincode": "110001", "phone": "6666666666"}
	if response := request(t, handler, http.MethodPost, "/user/addresses", third); response.Code != http.StatusCreated {
		t.Fatalf("third address returned %d: %s", response.Code, response.Body.String())
	}
	fourth := map[string]interface{}{"name": "Fourth", "line1": "4 Extra Road", "city": "Delhi", "state": "Delhi", "pincode": "110002", "phone": "5555555555"}
	response := request(t, handler, http.MethodPost, "/user/addresses", fourth)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("fourth address returned %d, want 400", response.Code)
	}
	if len(readUser(t, db).Addresses) != 3 {
		t.Fatalf("address limit was exceeded: %+v", readUser(t, db).Addresses)
	}
}
