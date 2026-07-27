// Package model defines the core domain types shared across the email
// campaign sender.
package model

// Customer represents a single recipient loaded from the input CSV.
type Customer struct {
	Name  string
	Email string
}
