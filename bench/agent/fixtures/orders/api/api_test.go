package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"example.com/orders/api"
	"example.com/orders/service"
	"example.com/orders/store"
)

func TestGetOrder(t *testing.T) {
	h := api.New(service.New(store.New(store.Order{ID: "a1", TotalCents: 1250})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/a1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}
