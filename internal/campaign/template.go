package campaign

import (
	"fmt"
	"io"
	"strings"
	"text/template"
)

// Validate parses tmplText and performs a dry-run Execute against sample,
// so a template that references an undefined field (or is otherwise
// malformed) fails fast at startup instead of during a live send. The
// parsed template is returned on success for reuse by Render.
//
// The body is treated as plain text (text/template), not HTML, per the
// current spec scope.
func Validate(tmplText string, sample any) (*template.Template, error) {
	tmpl, err := template.New("campaign").Option("missingkey=error").Parse(tmplText)
	if err != nil {
		return nil, fmt.Errorf("campaign: parse template: %w", err)
	}

	if err := tmpl.Execute(io.Discard, sample); err != nil {
		return nil, fmt.Errorf("campaign: dry-run render template: %w", err)
	}

	return tmpl, nil
}

// Render executes the already-parsed tmpl (as returned by Validate) against
// data and returns the rendered body. It does not re-parse the template
// text, since Render is called once per recipient (potentially ~1M times).
func Render(tmpl *template.Template, data any) (string, error) {
	var buf strings.Builder
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("campaign: render template: %w", err)
	}
	return buf.String(), nil
}
