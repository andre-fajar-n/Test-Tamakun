// Package provider defines the vendor-agnostic email-sending abstraction.
package provider

import "context"

// EmailProvider sends a single email. Implementations are swappable without
// any change to pipeline code, which depends only on this interface.
type EmailProvider interface {
	Send(ctx context.Context, to, subject, body string) error
}
