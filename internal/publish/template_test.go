package publish

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"ntfy-manager/internal/store"
)

func TestSimpleTemplate(t *testing.T) {
	tpl := &store.Template{Name: "alert", Syntax: "simple", Title: "{{service}} is {{ status }}", Message: "Host {{host.name}} ({{count}})",
		Priority: "{{level}}", Tags: "warning, {{service}}",
		Variables: json.RawMessage(`[{"name":"service","required":true},{"name":"level","default":"high"}]`)}
	if err := ValidateTemplate(tpl); err != nil {
		t.Fatal(err)
	}
	input, err := TemplateInput(url.Values{"status": {"down"}, "template": {"alert"}}, []byte(`{"service":"db","host":{"name":"n1"},"count":3}`))
	if err != nil {
		t.Fatal(err)
	}
	r, err := RenderTemplate(tpl, input)
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "db is down" || r.Message != "Host n1 (3)" || r.Priority != 4 || strings.Join(r.Tags, "|") != "warning|db" {
		t.Fatalf("unexpected result: %+v", r)
	}
	if _, err := RenderTemplate(tpl, map[string]any{}); err == nil || !strings.Contains(err.Error(), "service") {
		t.Fatalf("missing required value not reported: %v", err)
	}
}

func TestAdvancedTemplate(t *testing.T) {
	tpl := &store.Template{Name: "hook", Syntax: "advanced",
		Title:    `{{.repo | upper}}{{if .failed}} FAILED{{end}}`,
		Message:  `{{range .commits}}- {{.msg | trunc 5}}{{"\n"}}{{end}}{{.missing}}`,
		Priority: `{{if .failed}}urgent{{end}}`}
	if err := ValidateTemplate(tpl); err != nil {
		t.Fatal(err)
	}
	input, _ := TemplateInput(nil, []byte(`{"repo":"app","failed":true,"commits":[{"msg":"first commit"},{"msg":"two"}]}`))
	r, err := RenderTemplate(tpl, input)
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "APP FAILED" || r.Message != "- first…\n- two" || r.Priority != 5 {
		t.Fatalf("unexpected result: %+v", r)
	}
	bad := &store.Template{Name: "bad", Syntax: "advanced", Title: "{{.x", Message: "m"}
	if err := ValidateTemplate(bad); err == nil {
		t.Fatal("a template that does not parse was accepted")
	}
	huge := &store.Template{Name: "huge", Syntax: "advanced", Message: `{{range .items}}{{$.pad}}{{end}}`}
	items := make([]any, 2000)
	if _, err := RenderTemplate(huge, map[string]any{"items": items, "pad": strings.Repeat("x", 100)}); err == nil {
		t.Fatal("oversized output was not stopped")
	}
}

func TestTemplateNamesAndInput(t *testing.T) {
	for _, name := range []string{"", "Yes", "yes", "none", "has space", "-lead"} {
		if err := ValidateTemplate(&store.Template{Name: name, Syntax: "simple", Message: "m"}); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}
	input, err := TemplateInput(nil, []byte("plain text"))
	if err != nil || input["message"] != "plain text" {
		t.Fatalf("text body: %v %v", input, err)
	}
	if _, err := TemplateInput(nil, []byte(`{"broken`)); err == nil {
		t.Fatal("broken JSON was accepted")
	}
}
