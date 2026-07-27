package campaign

import "testing"

type sampleData struct {
	Name string
}

func TestValidate_ValidTemplate(t *testing.T) {
	tmpl, err := Validate("Hi {{.Name}}, welcome!", sampleData{Name: "Ada"})
	if err != nil {
		t.Fatalf("Validate returned unexpected error: %v", err)
	}
	if tmpl == nil {
		t.Fatal("Validate returned nil template on success")
	}
}

func TestValidate_MissingField(t *testing.T) {
	_, err := Validate("Hi {{.Nonexistent}}!", sampleData{Name: "Ada"})
	if err == nil {
		t.Fatal("Validate should have returned an error for an undefined field, got nil")
	}
}

func TestRender_UsesPreParsedTemplate(t *testing.T) {
	tmpl, err := Validate("Hi {{.Name}}!", sampleData{Name: "Ada"})
	if err != nil {
		t.Fatalf("Validate returned unexpected error: %v", err)
	}

	out, err := Render(tmpl, sampleData{Name: "Grace"})
	if err != nil {
		t.Fatalf("Render returned unexpected error: %v", err)
	}
	if want := "Hi Grace!"; out != want {
		t.Fatalf("Render() = %q, want %q", out, want)
	}

	out2, err := Render(tmpl, sampleData{Name: "Linus"})
	if err != nil {
		t.Fatalf("Render returned unexpected error: %v", err)
	}
	if want := "Hi Linus!"; out2 != want {
		t.Fatalf("Render() = %q, want %q", out2, want)
	}
}
