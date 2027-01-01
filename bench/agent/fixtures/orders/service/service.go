// Package service holds the order business logic.
package service

import (
	"fmt"

	"example.com/orders/store"
)

// Orders answers questions about orders.
type Orders struct {
	store *store.Store
}

// New returns an Orders service over the given store.
func New(s *store.Store) *Orders {
	return &Orders{store: s}
}

// Summary is what the service tells callers about an order.
type Summary struct {
	ID         string
	TotalCents int
}

// Summary returns the order with the given ID.
func (o *Orders) Summary(id string) (Summary, error) {
	order, err := o.store.Get(id)
	if err != nil {
		return Summary{}, fmt.Errorf("summary of order %q: %w", id, err)
	}
	return Summary{ID: order.ID, TotalCents: order.TotalCents}, nil
}
