// Package payments charges cards through the processor.
package payments

import (
	"context"
	"fmt"
)

const maxAttempts = 3

// Processor is the card processor's API.
type Processor interface {
	Charge(ctx context.Context, orderID string, cents int) error
}

// Client charges cards and retries failures.
type Client struct {
	processor Processor
}

// New returns a client for the given processor.
func New(p Processor) *Client {
	return &Client{processor: p}
}

// Charge charges an order, trying up to three times.
func (c *Client) Charge(ctx context.Context, orderID string, cents int) error {
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err = c.processor.Charge(ctx, orderID, cents); err == nil {
			return nil
		}
	}
	return fmt.Errorf("charge order %q: %w", orderID, err)
}
