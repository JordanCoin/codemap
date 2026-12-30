// Package store holds orders in memory.
package store

import (
	"errors"
	"sync"
)

// ErrNotFound is returned when no order has the given ID.
var ErrNotFound = errors.New("store: not found")

// ErrClosed is returned after Close.
var ErrClosed = errors.New("store: closed")

// Order is one stored order.
type Order struct {
	ID         string
	TotalCents int
}

// Store is an in-memory order store.
type Store struct {
	mu     sync.Mutex
	orders map[string]Order
	closed bool
}

// New returns a store holding the given orders.
func New(orders ...Order) *Store {
	s := &Store{orders: map[string]Order{}}
	for _, o := range orders {
		s.orders[o.ID] = o
	}
	return s
}

// Get returns the order with the given ID, or ErrNotFound.
func (s *Store) Get(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Order{}, ErrClosed
	}
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrNotFound
	}
	return o, nil
}

// Close makes every later call fail with ErrClosed.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}
