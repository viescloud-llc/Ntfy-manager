package publish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ntfy-manager/internal/store"
)

type fakeCounter int

func (f fakeCounter) CountDelivered(context.Context, string, string, time.Time) (int, error) {
	return int(f), nil
}

func rule(ruleType string, config any) store.Rule {
	raw, _ := json.Marshal(config)
	return store.Rule{ID: "r1", Name: "test rule", Type: ruleType, Config: raw, Enabled: true}
}

func evaluate(t *testing.T, r store.Rule, m *Message, env Env) Decision {
	t.Helper()
	if err := ValidateRule(r.Type, r.Config); err != nil {
		t.Fatalf("rule config rejected: %v", err)
	}
	if env.Now.IsZero() {
		env.Now = time.Now()
	}
	return NewEngine(fakeCounter(5)).Evaluate(context.Background(), []store.Rule{r}, m, env)
}

func TestParseRequestBodyKinds(t *testing.T) {
	cases := []struct {
		name           string
		headers        map[string]string
		query          string
		body           string
		text           string
		upload, opaque bool
	}{
		{name: "plain text body", body: " hello \n", text: "hello"},
		{name: "body overrides header message", headers: map[string]string{"X-Message": "from header"}, body: "from body", text: "from body"},
		{name: "header message with empty body", headers: map[string]string{"Message": `a\nb`}, text: "a\nb"},
		{name: "query message", query: "?m=from+query", text: "from query"},
		{name: "filename makes the body an upload", headers: map[string]string{"Filename": "a.txt", "Message": "note"}, body: "file", text: "note", upload: true},
		{name: "binary body is an upload", body: "\xff\xfe\x00", upload: true},
		{name: "long text is an upload", body: strings.Repeat("x", messageLimit+1), upload: true},
		{name: "attach URL keeps the body as text", headers: map[string]string{"Attach": "https://example.com/a.png"}, body: "see image", text: "see image"},
		{name: "template body is passed through", headers: map[string]string{"X-Template": "yes", "X-Message": "{{.a}}"}, body: `{"a":1}`, text: "{{.a}}", opaque: true},
		{name: "unifiedpush body is passed through", query: "?up=1", body: "\x00\x01", opaque: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/topic"+c.query, nil)
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			m := &Message{Topic: "topic"}
			if err := ParseRequest(r, []byte(c.body), m); err != nil {
				t.Fatal(err)
			}
			if m.Text != c.text || m.Upload != c.upload || m.BodyOpaque != c.opaque {
				t.Errorf("got text=%q upload=%v opaque=%v", m.Text, m.Upload, m.BodyOpaque)
			}
		})
	}
}

func TestParseRequestParameters(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/topic?delay=10m&Click=https://example.com", nil)
	r.Header.Set("t", "=?UTF-8?B?w7xuw68=?=")
	r.Header.Set("Priority", "urgent")
	r.Header.Set("Tags", "a, b ,,c")
	r.Header.Set("Content-Type", "text/markdown")
	m := &Message{}
	if err := ParseRequest(r, []byte("x"), m); err != nil {
		t.Fatal(err)
	}
	if m.Title != "ünï" || m.Priority != 5 || strings.Join(m.Tags, "|") != "a|b|c" || m.Delay != "10m" || m.Click != "https://example.com" || !m.Markdown {
		t.Errorf("unexpected message: %+v", m)
	}
	r.Header.Set("Priority", "extreme")
	if err := ParseRequest(r, nil, &Message{}); err == nil {
		t.Error("an unknown priority should be rejected")
	}
}

func TestParseJSON(t *testing.T) {
	body := `{"topic":"t1","title":"T","message":"line1\nline2","priority":4,"tags":["x","y"],
		"actions":[{"action":"view","label":"Open","url":"https://example.com"}],"markdown":true,"sequence_id":"s1"}`
	m := &Message{}
	if err := ParseJSON(httptest.NewRequest(http.MethodPost, "/", nil), []byte(body), m); err != nil {
		t.Fatal(err)
	}
	if m.Topic != "t1" || m.Text != "line1\nline2" || m.Priority != 4 || len(m.Tags) != 2 || !m.Markdown || m.SequenceID != "s1" || !strings.HasPrefix(m.Actions, "[") {
		t.Errorf("unexpected message: %+v", m)
	}
	for _, bad := range []string{`not json`, `{"message":"no topic"}`, `{"topic":"t","priority":9}`} {
		if err := ParseJSON(httptest.NewRequest(http.MethodPost, "/", nil), []byte(bad), &Message{}); err == nil {
			t.Errorf("%s should be rejected", bad)
		}
	}
}

func TestRender(t *testing.T) {
	m := &Message{Topic: "t1", Title: "Größe", Text: "a\nb", Priority: 2, Tags: []string{"x", "y"}, Markdown: true}
	method, path, h, body := m.Render()
	if method != http.MethodPost || path != "/t1" || string(body) != "a\nb" {
		t.Errorf("got %s %s %q", method, path, body)
	}
	if title, _ := headerDecoder.DecodeHeader(h.Get("X-Title")); title != "Größe" || strings.ContainsAny(h.Get("X-Title"), "öß") {
		t.Errorf("title must travel RFC 2047 encoded, got %q", h.Get("X-Title"))
	}
	if h.Get("X-Priority") != "2" || h.Get("X-Tags") != "x,y" || h.Get("X-Markdown") != "yes" || h.Get("X-Message") != "" {
		t.Errorf("unexpected headers: %v", h)
	}

	upload := &Message{Topic: "t1", Text: "line1\nline2", Upload: true, Body: []byte{1, 2, 3}, Filename: "f.bin"}
	_, _, h, body = upload.Render()
	if msg, _ := headerDecoder.DecodeHeader(h.Get("X-Message")); msg != "line1\nline2" || len(body) != 3 {
		t.Errorf("an upload carries its message in a header, got %q", h.Get("X-Message"))
	}

	del := &Message{Topic: "t1", SequenceID: "s1", Control: "delete"}
	if method, path, _, _ := del.Render(); method != http.MethodDelete || path != "/t1/s1" {
		t.Errorf("got %s %s", method, path)
	}
	clr := &Message{Topic: "t1", SequenceID: "s1", Control: "clear"}
	if method, path, _, _ := clr.Render(); method != http.MethodPut || path != "/t1/s1/clear" {
		t.Errorf("got %s %s", method, path)
	}
}

func TestSender(t *testing.T) {
	sender := func(mode string) store.Sender { return store.Sender{Mode: mode} }
	cases := []struct {
		name         string
		cfg          store.Sender
		title, text  string
		wantTitle    string
		wantText     string
		wantTags     string
		defaultTitle string
	}{
		{name: "hidden changes nothing", cfg: sender(SenderHidden), title: "T", text: "M", wantTitle: "T", wantText: "M"},
		{name: "hidden still applies the default title", cfg: sender(SenderHidden), text: "M", defaultTitle: "Alerts", wantTitle: "Alerts", wantText: "M"},
		{name: "tag", cfg: sender(SenderTag), title: "T", text: "M", wantTitle: "T", wantText: "M", wantTags: "CI-Bot"},
		{name: "title prefix", cfg: sender(SenderTitlePrefix), title: "T", text: "M", wantTitle: "[CI Bot] T", wantText: "M"},
		{name: "title prefix without a title", cfg: sender(SenderTitlePrefix), text: "M", wantTitle: "[CI Bot]", wantText: "M"},
		{name: "title suffix", cfg: sender(SenderTitleSuffix), title: "T", text: "M", wantTitle: "T (CI Bot)", wantText: "M"},
		{name: "body header", cfg: sender(SenderBodyHeader), title: "T", text: "M", wantTitle: "T", wantText: "From CI Bot:\nM"},
		{name: "body footer", cfg: sender(SenderBodyFooter), title: "T", text: "M", wantTitle: "T", wantText: "M\n\n— CI Bot"},
		{name: "own template", cfg: store.Sender{Mode: SenderTitlePrefix, Template: "{publisher}@{topic}: "}, title: "T", text: "M", wantTitle: "CI Bot@Alerts: T", wantText: "M"},
		{name: "custom", cfg: store.Sender{Mode: SenderCustom, Title: "{title} / {publisher}", Message: "{message} ({title})", Tag: "by {publisher}"},
			title: "T", text: "M", wantTitle: "T / CI Bot", wantText: "M (T)", wantTags: "by-CI-Bot"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := &Message{Title: c.title, Text: c.text}
			ApplySender(m, c.cfg, "CI Bot", "Alerts", c.defaultTitle)
			if m.Title != c.wantTitle || m.Text != c.wantText || strings.Join(m.Tags, ",") != c.wantTags {
				t.Errorf("got title=%q text=%q tags=%v", m.Title, m.Text, m.Tags)
			}
		})
	}

	up := &Message{UnifiedPush: true, Body: []byte("payload")}
	if changes := ApplySender(up, sender(SenderTitlePrefix), "CI Bot", "Alerts", "Alerts"); changes != nil || up.Title != "" {
		t.Error("UnifiedPush payloads must not be rewritten")
	}
}

func TestResolveSender(t *testing.T) {
	global := store.Sender{Mode: SenderTag}
	topic, pub, perm := &store.Sender{Mode: SenderTitlePrefix}, &store.Sender{Mode: SenderBodyFooter}, &store.Sender{Mode: SenderHidden}
	if got := ResolveSender(global, nil, nil, nil).Mode; got != SenderTag {
		t.Errorf("global default: got %s", got)
	}
	if got := ResolveSender(global, topic, nil, nil).Mode; got != SenderTitlePrefix {
		t.Errorf("topic beats global: got %s", got)
	}
	if got := ResolveSender(global, topic, pub, nil).Mode; got != SenderBodyFooter {
		t.Errorf("publisher beats topic: got %s", got)
	}
	if got := ResolveSender(global, topic, pub, perm).Mode; got != SenderHidden {
		t.Errorf("permission beats publisher: got %s", got)
	}
	if got := ResolveSender(store.Sender{}, nil, nil, nil).Mode; got != SenderHidden {
		t.Errorf("nothing set means hidden: got %s", got)
	}
}

func TestRules(t *testing.T) {
	t.Run("max priority", func(t *testing.T) {
		m := &Message{Priority: 5}
		if d := evaluate(t, rule(RuleMaxPriority, maxPriorityConfig{Max: 3, Mode: "clamp"}), m, Env{}); d.Rejected || m.Priority != 3 || len(d.Changes) != 1 {
			t.Errorf("clamp: %+v priority=%d", d, m.Priority)
		}
		if d := evaluate(t, rule(RuleMaxPriority, maxPriorityConfig{Max: 3, Mode: "reject"}), &Message{Priority: 4}, Env{}); !d.Rejected || d.Status != http.StatusForbidden {
			t.Errorf("reject: %+v", d)
		}
		if d := evaluate(t, rule(RuleMaxPriority, maxPriorityConfig{Max: 2, Mode: "reject"}), &Message{}, Env{}); !d.Rejected {
			t.Error("an unset priority counts as 3")
		}
	})

	t.Run("rate limit", func(t *testing.T) {
		// The fake counter always reports 5 delivered messages.
		if d := evaluate(t, rule(RuleRateLimit, rateLimitConfig{Limit: 6, WindowSeconds: 60, Scope: "publisher"}), &Message{}, Env{}); d.Rejected {
			t.Errorf("below the limit: %+v", d)
		}
		if d := evaluate(t, rule(RuleRateLimit, rateLimitConfig{Limit: 5, WindowSeconds: 60, Scope: "topic"}), &Message{}, Env{}); !d.Rejected || d.Status != http.StatusTooManyRequests {
			t.Errorf("at the limit: %+v", d)
		}
	})

	t.Run("size limit", func(t *testing.T) {
		r := rule(RuleSizeLimit, sizeLimitConfig{MaxMessageBytes: 5, MaxAttachmentBytes: 10})
		if d := evaluate(t, r, &Message{Text: "12345"}, Env{}); d.Rejected {
			t.Errorf("at the limit: %+v", d)
		}
		if d := evaluate(t, r, &Message{Text: "123456"}, Env{}); !d.Rejected || d.Status != http.StatusRequestEntityTooLarge {
			t.Errorf("over the limit: %+v", d)
		}
		if d := evaluate(t, r, &Message{Upload: true, Body: make([]byte, 11)}, Env{}); !d.Rejected {
			t.Errorf("large attachment: %+v", d)
		}
	})

	t.Run("features", func(t *testing.T) {
		strip := rule(RuleFeatures, featuresConfig{Deny: []string{FeatClick, FeatEmail, FeatUpload}, Mode: "strip"})
		m := &Message{Click: "https://example.com", Email: "a@example.com", Icon: "https://example.com/i.png"}
		if d := evaluate(t, strip, m, Env{}); d.Rejected || m.Click != "" || m.Email != "" || m.Icon == "" || len(d.Changes) != 2 {
			t.Errorf("strip: %+v %+v", d, m)
		}
		if d := evaluate(t, strip, &Message{Upload: true, Body: []byte("x")}, Env{}); !d.Rejected {
			t.Error("an upload cannot be stripped and must be rejected")
		}
		reject := rule(RuleFeatures, featuresConfig{Deny: []string{FeatActions}, Mode: "reject"})
		if d := evaluate(t, reject, &Message{Actions: "view, Open, https://example.com"}, Env{}); !d.Rejected {
			t.Errorf("reject: %+v", d)
		}
	})

	t.Run("time window", func(t *testing.T) {
		at := func(s string) Env {
			ts, err := time.Parse(time.RFC3339, s)
			if err != nil {
				t.Fatal(err)
			}
			return Env{Now: ts}
		}
		office := rule(RuleTimeWindow, timeWindowConfig{Timezone: "Europe/Berlin", Days: []int{1, 2, 3, 4, 5}, Start: "08:00", End: "18:00", Mode: "allow"})
		// 2026-06-01 is a Monday; Berlin is UTC+2 in June.
		if d := evaluate(t, office, &Message{}, at("2026-06-01T07:00:00Z")); d.Rejected {
			t.Errorf("09:00 Berlin on a Monday is inside: %+v", d)
		}
		if d := evaluate(t, office, &Message{}, at("2026-06-01T05:30:00Z")); !d.Rejected {
			t.Error("07:30 Berlin is before opening")
		}
		if d := evaluate(t, office, &Message{}, at("2026-06-06T10:00:00Z")); !d.Rejected {
			t.Error("Saturday is outside")
		}
		quiet := rule(RuleTimeWindow, timeWindowConfig{Timezone: "UTC", Days: []int{5}, Start: "22:00", End: "06:00", Mode: "deny"})
		// 2026-06-05 is a Friday. The overnight window belongs to the day it starts on.
		if d := evaluate(t, quiet, &Message{}, at("2026-06-05T23:00:00Z")); !d.Rejected {
			t.Error("Friday 23:00 is inside the quiet window")
		}
		if d := evaluate(t, quiet, &Message{}, at("2026-06-06T03:00:00Z")); !d.Rejected {
			t.Error("Saturday 03:00 still belongs to Friday's window")
		}
		if d := evaluate(t, quiet, &Message{}, at("2026-06-05T03:00:00Z")); d.Rejected {
			t.Error("Friday 03:00 belongs to Thursday's window, which is not selected")
		}
		if d := evaluate(t, quiet, &Message{}, at("2026-06-06T12:00:00Z")); d.Rejected {
			t.Error("noon is outside")
		}
	})

	t.Run("content filter", func(t *testing.T) {
		deny := rule(RuleContent, contentConfig{Patterns: []string{`password\s*[:=]`}, Fields: []string{"title", "message"}, Mode: "deny", CaseInsensitive: true})
		if d := evaluate(t, deny, &Message{Text: "PASSWORD: hunter2"}, Env{}); !d.Rejected {
			t.Error("matching content must be rejected")
		}
		if d := evaluate(t, deny, &Message{Text: "all fine", Tags: []string{"password:"}}, Env{}); d.Rejected {
			t.Error("tags are not among the checked fields")
		}
		require := rule(RuleContent, contentConfig{Patterns: []string{`^\[prod\]`}, Fields: []string{"title"}, Mode: "require"})
		if d := evaluate(t, require, &Message{Title: "[prod] disk"}, Env{}); d.Rejected {
			t.Errorf("required pattern present: %+v", d)
		}
		if d := evaluate(t, require, &Message{Title: "disk"}, Env{}); !d.Rejected {
			t.Error("required pattern missing")
		}
	})

	t.Run("ip allowlist", func(t *testing.T) {
		r := rule(RuleIPAllowlist, ipAllowlistConfig{CIDRs: []string{"10.0.0.0/8", "203.0.113.7", "2001:db8::/32"}})
		for ip, rejected := range map[string]bool{"10.1.2.3": false, "203.0.113.7": false, "203.0.113.8": true, "2001:db8::1": false, "2001:db9::1": true, "": true, "::ffff:10.0.0.1": false} {
			if d := evaluate(t, r, &Message{}, Env{IP: ip}); d.Rejected != rejected {
				t.Errorf("%q: rejected=%v, want %v", ip, d.Rejected, rejected)
			}
		}
	})

	t.Run("dedupe", func(t *testing.T) {
		e := NewEngine(fakeCounter(0))
		r := []store.Rule{rule(RuleDedupe, dedupeConfig{WindowSeconds: 60})}
		env := Env{PublisherID: "p", TopicID: "t", Now: time.Now()}
		first := e.Evaluate(context.Background(), r, &Message{Text: "same"}, env)
		if first.Rejected {
			t.Fatal("first copy must pass")
		}
		if d := e.Evaluate(context.Background(), r, &Message{Text: "same"}, env); d.Rejected {
			t.Error("a message that was never delivered must not count as seen")
		}
		e.Commit(first)
		if d := e.Evaluate(context.Background(), r, &Message{Text: "same"}, env); !d.Rejected || d.Status != http.StatusConflict {
			t.Errorf("duplicate: %+v", d)
		}
		if d := e.Evaluate(context.Background(), r, &Message{Text: "other"}, env); d.Rejected {
			t.Error("different text is not a duplicate")
		}
		if d := e.Evaluate(context.Background(), r, &Message{Text: "same", SequenceID: "s"}, env); d.Rejected {
			t.Error("updates by sequence ID repeat on purpose")
		}
		env.Now = env.Now.Add(2 * time.Minute)
		if d := e.Evaluate(context.Background(), r, &Message{Text: "same"}, env); d.Rejected {
			t.Error("the window has passed")
		}
	})

	t.Run("control requests skip content rules", func(t *testing.T) {
		del := &Message{Control: "delete", SequenceID: "s"}
		require := rule(RuleContent, contentConfig{Patterns: []string{"x"}, Fields: []string{"message"}, Mode: "require"})
		if d := evaluate(t, require, del, Env{}); d.Rejected {
			t.Error("a delete has no content to check")
		}
		if d := evaluate(t, rule(RuleIPAllowlist, ipAllowlistConfig{CIDRs: []string{"10.0.0.0/8"}}), del, Env{IP: "192.0.2.1"}); !d.Rejected {
			t.Error("the IP allowlist still applies to deletes")
		}
	})

	t.Run("a broken rule fails closed", func(t *testing.T) {
		broken := store.Rule{ID: "r", Name: "broken", Type: "no_such_type", Enabled: true}
		d := NewEngine(fakeCounter(0)).Evaluate(context.Background(), []store.Rule{broken}, &Message{}, Env{Now: time.Now()})
		if !d.Rejected || d.Status != http.StatusInternalServerError {
			t.Errorf("got %+v", d)
		}
	})
}

func TestValidateRuleRejectsBadConfig(t *testing.T) {
	bad := map[string]any{
		RuleRateLimit:   rateLimitConfig{Limit: 1, WindowSeconds: 0, Scope: "publisher"},
		RuleMaxPriority: maxPriorityConfig{Max: 6, Mode: "clamp"},
		RuleSizeLimit:   sizeLimitConfig{},
		RuleFeatures:    featuresConfig{Deny: []string{"teleport"}, Mode: "reject"},
		RuleTimeWindow:  timeWindowConfig{Timezone: "Mars/Olympus", Start: "08:00", End: "18:00", Mode: "allow"},
		RuleContent:     contentConfig{Patterns: []string{"("}, Fields: []string{"title"}, Mode: "deny"},
		RuleIPAllowlist: ipAllowlistConfig{CIDRs: []string{"not-an-ip"}},
		RuleDedupe:      dedupeConfig{WindowSeconds: 0},
		"no_such_type":  struct{}{},
	}
	for ruleType, config := range bad {
		raw, _ := json.Marshal(config)
		if err := ValidateRule(ruleType, raw); err == nil {
			t.Errorf("%s: bad config was accepted", ruleType)
		}
	}
}

func TestAPIKeyExtraction(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/t", nil)
	r.Header.Set("Authorization", "Bearer nmk_abc_secret")
	if got := apiKey(r); got != "nmk_abc_secret" {
		t.Errorf("bearer: %q", got)
	}
	r = httptest.NewRequest(http.MethodPost, "/t", nil)
	r.SetBasicAuth("", "nmk_abc_secret")
	if got := apiKey(r); got != "nmk_abc_secret" {
		t.Errorf("basic: %q", got)
	}
	// "Bearer nmk_abc_secret", base64url without padding, as ntfy's auth parameter expects.
	r = httptest.NewRequest(http.MethodGet, "/t/publish?auth=QmVhcmVyIG5ta19hYmNfc2VjcmV0", nil)
	if got := apiKey(r); got != "nmk_abc_secret" {
		t.Errorf("auth parameter: %q", got)
	}
	if got := apiKey(httptest.NewRequest(http.MethodPost, "/t", nil)); got != "" {
		t.Errorf("no credentials: %q", got)
	}
}
