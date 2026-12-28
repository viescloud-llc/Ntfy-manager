package publish

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"text/template"
	"unicode/utf8"

	"ntfy-manager/internal/store"
)

// Limits that keep a template, its input and its output within reason.
const (
	templateSourceLimit = 16 << 10 // one field of a template
	templateInputLimit  = 1 << 20  // the values a publisher sends
	templateOutputLimit = 64 << 10 // one rendered field
)

var templateNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Names a manager template cannot have, because ntfy or the manager give them a meaning.
var reservedTemplateNames = map[string]bool{"yes": true, "no": true, "true": true, "false": true, "on": true, "off": true, "none": true, "0": true, "1": true}

// TemplateVariable describes one value a template expects from the publisher.
type TemplateVariable struct {
	Name        string `json:"name"`
	Required    bool   `json:"required"`
	Default     string `json:"default"`
	Description string `json:"description"`
}

// Rendered is the notification a template produced. Empty fields leave the message as it is.
type Rendered struct {
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	Priority int      `json:"priority"`
	Tags     []string `json:"tags"`
	Click    string   `json:"click"`
	Icon     string   `json:"icon"`
	Attach   string   `json:"attach"`
	Actions  string   `json:"actions"`
	Markdown bool     `json:"markdown"`
}

// templateFields lists the templated fields of a template, by name.
func templateFields(t *store.Template) [][2]string {
	return [][2]string{{"title", t.Title}, {"message", t.Message}, {"priority", t.Priority}, {"tags", t.Tags},
		{"click", t.Click}, {"icon", t.Icon}, {"attach", t.Attach}, {"actions", t.Actions}}
}

// TemplateVariables decodes the variable list stored with a template.
func TemplateVariables(t *store.Template) ([]TemplateVariable, error) {
	var vars []TemplateVariable
	if len(t.Variables) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(t.Variables, &vars); err != nil {
		return nil, fmt.Errorf("variables must be a list: %v", err)
	}
	return vars, nil
}

// ValidateTemplate checks a template before it is saved, including that every field parses.
func ValidateTemplate(t *store.Template) error {
	if !templateNameRe.MatchString(t.Name) {
		return errors.New("name may only contain lower-case letters, digits, - and _ (64 at most), and must start with a letter or digit")
	}
	if reservedTemplateNames[t.Name] {
		return fmt.Errorf("the name %q is reserved", t.Name)
	}
	if t.Syntax != "simple" && t.Syntax != "advanced" {
		return errors.New("syntax must be simple or advanced")
	}
	if strings.TrimSpace(t.Title) == "" && strings.TrimSpace(t.Message) == "" {
		return errors.New("a template needs a title or a message")
	}
	vars, err := TemplateVariables(t)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, v := range vars {
		if !simpleNameRe.MatchString(v.Name) || strings.Contains(v.Name, ".") {
			return fmt.Errorf("variable name %q may only contain letters, digits, - and _", v.Name)
		}
		if seen[v.Name] {
			return fmt.Errorf("variable %q is listed twice", v.Name)
		}
		seen[v.Name] = true
	}
	if len(t.Sample) > 0 {
		var sample map[string]any
		if err := json.Unmarshal(t.Sample, &sample); err != nil {
			return errors.New("the sample input must be a JSON object")
		}
	}
	for _, f := range templateFields(t) {
		if len(f[1]) > templateSourceLimit {
			return fmt.Errorf("%s is too long (%d KB at most)", f[0], templateSourceLimit>>10)
		}
		if t.Syntax == "advanced" {
			if _, err := parseAdvanced(f[0], f[1]); err != nil {
				return fmt.Errorf("%s: %v", f[0], cleanTemplateError(err))
			}
		}
	}
	return nil
}

// TemplateInput collects the values for a template from a publish request: query parameters
// first, then the body, which wins. A JSON object body supplies its fields; any other text
// body is available as "message".
func TemplateInput(query url.Values, body []byte) (map[string]any, error) {
	if len(body) > templateInputLimit {
		return nil, fmt.Errorf("the values for a template may be %d KB at most", templateInputLimit>>10)
	}
	vars := map[string]any{}
	for key, vals := range query {
		switch strings.ToLower(key) {
		case "template", "tpl", "x-template", "auth":
			continue
		}
		if len(vals) > 0 {
			vars[key] = vals[0]
		}
	}
	trimmed := bytes.TrimSpace(body)
	switch {
	case len(trimmed) == 0:
	case trimmed[0] == '{':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			return nil, fmt.Errorf("the request body is not valid JSON: %v", err)
		}
		for k, v := range obj {
			vars[k] = v
		}
	case !utf8.Valid(trimmed):
		return nil, errors.New("the values for a template must be JSON or text")
	default:
		vars["message"] = string(trimmed)
	}
	return vars, nil
}

// RenderTemplate fills a template with the given values.
func RenderTemplate(t *store.Template, input map[string]any) (*Rendered, error) {
	declared, err := TemplateVariables(t)
	if err != nil {
		return nil, err
	}
	vars := make(map[string]any, len(input)+len(declared))
	for k, v := range input {
		vars[k] = v
	}
	var missing []string
	for _, d := range declared {
		if v, ok := vars[d.Name]; ok && v != nil && v != "" {
			continue
		}
		switch {
		case d.Default != "":
			vars[d.Name] = d.Default
		case d.Required:
			missing = append(missing, d.Name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("missing required value: %s", strings.Join(missing, ", "))
	}

	out := map[string]string{}
	for _, f := range templateFields(t) {
		if strings.TrimSpace(f[1]) == "" {
			continue
		}
		var text string
		if t.Syntax == "advanced" {
			text, err = renderAdvanced(f[0], f[1], vars)
		} else {
			text, err = renderSimple(f[1], vars)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %v", f[0], err)
		}
		out[f[0]] = strings.TrimSpace(text)
	}
	r := &Rendered{Title: oneLine(out["title"]), Message: out["message"], Tags: splitTags(out["tags"]),
		Click: oneLine(out["click"]), Icon: oneLine(out["icon"]), Attach: oneLine(out["attach"]), Actions: out["actions"], Markdown: t.Markdown}
	if r.Priority, err = ParsePriority(oneLine(out["priority"])); err != nil {
		return nil, fmt.Errorf("priority: %v", err)
	}
	if r.Title == "" && r.Message == "" {
		return nil, errors.New("the template produced neither a title nor a message")
	}
	return r, nil
}

// Apply puts the rendered fields into the message. What the template leaves empty keeps the
// value the publisher sent as a header or parameter, if any.
func (r *Rendered) Apply(m *Message) {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&m.Title, r.Title)
	set(&m.Text, r.Message)
	set(&m.Click, r.Click)
	set(&m.Icon, r.Icon)
	set(&m.Attach, r.Attach)
	set(&m.Actions, r.Actions)
	if r.Priority != 0 {
		m.Priority = r.Priority
	}
	if len(r.Tags) > 0 {
		m.Tags = r.Tags
	}
	if r.Markdown {
		m.Markdown = true
	}
}

func oneLine(v string) string {
	return strings.Join(strings.Fields(v), " ")
}

// ---- simple syntax: {{name}} and {{a.b}} placeholders, nothing else ----

var (
	simpleNameRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	simpleFieldRe = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)
)

func renderSimple(src string, vars map[string]any) (string, error) {
	text := simpleFieldRe.ReplaceAllStringFunc(src, func(match string) string {
		name := simpleFieldRe.FindStringSubmatch(match)[1]
		return formatValue(lookup(vars, name))
	})
	if len(text) > templateOutputLimit {
		return "", fmt.Errorf("the result is longer than %d KB", templateOutputLimit>>10)
	}
	return text, nil
}

// lookup finds a value by name; a dotted name walks into nested objects.
func lookup(vars map[string]any, name string) any {
	if v, ok := vars[name]; ok {
		return v
	}
	var cur any = vars
	for _, part := range strings.Split(name, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = obj[part]; !ok {
			return nil
		}
	}
	return cur
}

func formatValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

// ---- advanced syntax: Go templates, as ntfy's own templates use ----

var templateFuncs = template.FuncMap{
	"upper":     strings.ToUpper,
	"lower":     strings.ToLower,
	"trim":      strings.TrimSpace,
	"title":     func(s string) string { return strings.ToUpper(s[:min(1, len(s))]) + s[min(1, len(s)):] },
	"contains":  func(sub, s string) bool { return strings.Contains(s, sub) },
	"hasPrefix": func(prefix, s string) bool { return strings.HasPrefix(s, prefix) },
	"hasSuffix": func(suffix, s string) bool { return strings.HasSuffix(s, suffix) },
	"replace":   func(old, new, s string) string { return strings.ReplaceAll(s, old, new) },
	"join": func(sep string, list any) string {
		items, _ := list.([]any)
		parts := make([]string, len(items))
		for i, item := range items {
			parts[i] = formatValue(item)
		}
		return strings.Join(parts, sep)
	},
	"trunc": func(n int, s string) string {
		r := []rune(s)
		if n < 0 || len(r) <= n {
			return s
		}
		return string(r[:n]) + "…"
	},
	"default": func(fallback, v any) any {
		if v == nil || v == "" {
			return fallback
		}
		return v
	},
	"toJson": func(v any) string { return formatValue(v) },
}

func parseAdvanced(name, src string) (*template.Template, error) {
	return template.New(name).Funcs(templateFuncs).Option("missingkey=zero").Parse(src)
}

// limitedWriter stops a template that produces too much output.
type limitedWriter struct {
	buf bytes.Buffer
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > templateOutputLimit {
		return 0, fmt.Errorf("the result is longer than %d KB", templateOutputLimit>>10)
	}
	return w.buf.Write(p)
}

func renderAdvanced(name, src string, vars map[string]any) (string, error) {
	tpl, err := parseAdvanced(name, src)
	if err != nil {
		return "", cleanTemplateError(err)
	}
	var w limitedWriter
	if err := tpl.Execute(&w, vars); err != nil {
		return "", cleanTemplateError(err)
	}
	// A value that is absent prints as "<no value>" in Go templates; show nothing instead.
	return strings.ReplaceAll(w.buf.String(), "<no value>", ""), nil
}

// cleanTemplateError drops the "template: name:1:2:" prefix Go puts in front of its messages.
func cleanTemplateError(err error) error {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "template: ")
	if i := strings.Index(msg, ": "); i >= 0 && i < 40 {
		msg = "at " + msg[:i] + ": " + msg[i+2:]
	}
	return errors.New(msg)
}

// templateChoice is what a publish request asks for regarding templates.
type templateChoice int

const (
	templateNone   templateChoice = iota // no template named
	templateOptOut                       // explicitly none (template=no)
	templateInline                       // ntfy's own inline templating (template=yes)
	templateNamed                        // a template by name
)

// templateRequest reads the template parameter of a publish request.
func templateRequest(r *http.Request) (templateChoice, string) {
	v := strings.TrimSpace(param(r, "template"))
	switch {
	case v == "":
		return templateNone, ""
	case falsy(v) || strings.EqualFold(v, "none"):
		return templateOptOut, ""
	case truthy(v):
		return templateInline, ""
	}
	return templateNamed, strings.ToLower(v)
}
