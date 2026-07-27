// Package validate provides syntax-only email validation and normalization.
//
// No network or MX lookups are performed: the goal is to avoid wasting
// send attempts on obviously malformed input, not to verify deliverability.
package validate

import (
	"regexp"
	"strings"
)

// emailPattern is an RFC-5322-ish syntax check: local-part@domain, where the
// domain has at least one dot and a TLD of at least two letters. It is
// intentionally permissive within each part rather than a full implementation
// of the RFC 5322 grammar.
var emailPattern = regexp.MustCompile(`^[a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*\.[a-zA-Z]{2,}$`)

// Normalize trims surrounding whitespace and lowercases the email so that
// the same address always maps to the same dedup/resume key.
func Normalize(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// IsValid reports whether email is syntactically a valid address. It does
// not perform any network or MX lookups. Callers should pass an already
// Normalize-d email for consistent results.
func IsValid(email string) bool {
	if email == "" {
		return false
	}
	return emailPattern.MatchString(email)
}
