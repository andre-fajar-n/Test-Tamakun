package validate

import "testing"

func TestIsValid(t *testing.T) {
	cases := []struct {
		name  string
		email string
		want  bool
	}{
		{"empty string", "", false},
		{"simple valid", "user@example.com", true},
		{"valid with subdomain", "user@mail.example.com", true},
		{"valid with plus tag", "user+tag@example.com", true},
		{"valid with dots in local part", "first.last@example.com", true},
		{"missing at sign", "userexample.com", false},
		{"missing domain", "user@", false},
		{"missing local part", "@example.com", false},
		{"missing tld", "user@example", false},
		{"tld too short", "user@example.c", false},
		{"double at sign", "user@@example.com", false},
		{"whitespace inside", "us er@example.com", false},
		{"trailing dot in domain", "user@example.com.", false},
		{"leading dot in domain", "user@.example.com", false},
		{"consecutive dots in domain", "user@example..com", false},
		{"uppercase valid", "User@Example.COM", true},
		{"single char local and domain", "a@b.co", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsValid(tc.email); got != tc.want {
				t.Errorf("IsValid(%q) = %v, want %v", tc.email, got, tc.want)
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	cases := []struct {
		name  string
		email string
		want  string
	}{
		{"trims whitespace", "  user@example.com  ", "user@example.com"},
		{"lowercases", "User@Example.COM", "user@example.com"},
		{"trims and lowercases", "  User@Example.COM  ", "user@example.com"},
		{"already normalized", "user@example.com", "user@example.com"},
		{"empty string", "", ""},
		{"tabs and newlines", "\tuser@example.com\n", "user@example.com"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Normalize(tc.email); got != tc.want {
				t.Errorf("Normalize(%q) = %q, want %q", tc.email, got, tc.want)
			}
		})
	}
}

func TestNormalizeThenIsValid(t *testing.T) {
	// Mixed-case, padded input should normalize and validate correctly,
	// mirroring how the pipeline will chain these two calls.
	email := "  Mixed.Case+Tag@Sub.Example.COM  "
	norm := Normalize(email)
	if norm != "mixed.case+tag@sub.example.com" {
		t.Fatalf("unexpected normalized form: %q", norm)
	}
	if !IsValid(norm) {
		t.Errorf("IsValid(%q) = false, want true", norm)
	}
}
