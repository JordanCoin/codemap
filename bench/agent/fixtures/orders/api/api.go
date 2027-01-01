// Package api serves orders over HTTP.
package api

import (
	"encoding/json"
	"net/http"

	"example.com/orders/service"
)

// New returns the HTTP handler for the given service.
func New(orders *service.Orders) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		summary, err := orders.Summary(r.PathValue("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          summary.ID,
			"total_cents": summary.TotalCents,
		})
	})
	return mux
}
