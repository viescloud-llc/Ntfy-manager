// Package publish is the ntfy-compatible publishing endpoint: it authenticates the publisher,
// checks permission and rules, applies sender visibility, and forwards the message to ntfy.
package publish

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ntfy treats a text body longer than this as an attachment.
const messageLimit = 4096

// Feature names used by rules and the audit log.
const (
	FeatUpload      = "attachment_upload"
	FeatAttachURL   = "attachment_url"
	FeatActions     = "actions"
	FeatClick       = "click"
	FeatIcon        = "icon"
	FeatEmail       = "email"
	FeatCall        = "call"
	FeatDelay       = "delay"
	FeatMarkdown    = "markdown"
	FeatTemplate    = "template"
	FeatTags        = "tags"
	FeatUnifiedPush = "unifiedpush"
	FeatNoCache     = "no_cache"
	FeatNoFirebase  = "no_firebase"
	FeatSequence    = "sequence"
)

// AllFeatures lists every feature a rule can deny.
var AllFeatures = []string{FeatUpload, FeatAttachURL, FeatActions, FeatClick, FeatIcon, FeatEmail, FeatCall,
	FeatDelay, FeatMarkdown, FeatTemplate, FeatTags, FeatUnifiedPush, FeatNoCache, FeatNoFirebase, FeatSequence}

// Message is a publish request in normalised form. It is parsed from any of ntfy's publish
// styles and always forwarded the same way: parameters as X- headers, content as the body.
type Message struct {
	Topic string
	// Control is "delete" or "clear" for requests that act on an earlier notification.
	Control string

	Title    string
	Text     string
	Priority int // 0 means not set (ntfy uses 3)
	Tags     []string

	Delay, Actions, Click, Icon, Attach, Filename, Email, Call string
	Markdown                                                   bool
	Cache, Firebase, Template, PollID, SequenceID              string
	UnifiedPush                                                bool

	// Body is sent as-is when it is an upload, template data or a UnifiedPush payload;
	// otherwise the body sent to ntfy is Text.
	Body       []byte
	BodyOpaque bool
	Upload     bool
}

// paramAliases mirrors the header and query names ntfy accepts for each parameter.
var paramAliases = map[string][]string{
	"message":     {"x-message", "message", "m"},
	"title":       {"x-title", "title", "t"},
	"priority":    {"x-priority", "priority", "prio", "p"},
	"tags":        {"x-tags", "tags", "tag", "ta"},
	"delay":       {"x-delay", "delay", "x-at", "at", "x-in", "in"},
	"actions":     {"x-actions", "actions", "action"},
	"click":       {"x-click", "click"},
	"icon":        {"x-icon", "icon"},
	"attach":      {"x-attach", "attach", "a"},
	"filename":    {"x-filename", "filename", "file", "f"},
	"markdown":    {"x-markdown", "markdown", "md"},
	"email":       {"x-email", "x-e-mail", "email", "e-mail", "mail", "e"},
	"call":        {"x-call", "call"},
	"cache":       {"x-cache", "cache"},
	"firebase":    {"x-firebase", "firebase"},
	"unifiedpush": {"x-unifiedpush", "unifiedpush", "up"},
	"template":    {"x-template", "template", "tpl"},
	"poll-id":     {"x-poll-id", "poll-id"},
	"sequence-id": {"x-sequence-id", "sequence-id"},
}

var headerDecoder = new(mime.WordDecoder)

// param returns a publish parameter from the headers, then the query string.
func param(r *http.Request, name string) string {
	for _, alias := range paramAliases[name] {
		if v := strings.TrimSpace(r.Header.Get(alias)); v != "" {
			if decoded, err := headerDecoder.DecodeHeader(v); err == nil {
				return decoded
			}
			return v
		}
	}
	query := r.URL.Query()
	for _, alias := range paramAliases[name] {
		for key, vals := range query {
			if strings.EqualFold(key, alias) && len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
				return strings.TrimSpace(vals[0])
			}
		}
	}
	return ""
}

func truthy(v string) bool {
	switch strings.ToLower(v) {
	case "1", "yes", "true", "on":
		return true
	}
	return false
}

func falsy(v string) bool {
	switch strings.ToLower(v) {
	case "0", "no", "false", "off":
		return true
	}
	return false
}

// ParsePriority accepts ntfy's numbers and names. Empty means not set.
func ParsePriority(v string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return 0, nil
	case "1", "min":
		return 1, nil
	case "2", "low":
		return 2, nil
	case "3", "default":
		return 3, nil
	case "4", "high":
		return 4, nil
	case "5", "max", "urgent":
		return 5, nil
	}
	return 0, fmt.Errorf("invalid priority %q: use 1 to 5, or min, low, default, high, max", v)
}

func splitTags(v string) []string {
	var out []string
	for _, t := range strings.Split(v, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// jsonMessage is the body of ntfy's JSON publishing format.
type jsonMessage struct {
	Topic      string          `json:"topic"`
	SequenceID string          `json:"sequence_id"`
	Title      string          `json:"title"`
	Message    string          `json:"message"`
	Priority   int             `json:"priority"`
	Tags       []string        `json:"tags"`
	Click      string          `json:"click"`
	Icon       string          `json:"icon"`
	Actions    json.RawMessage `json:"actions"`
	Attach     string          `json:"attach"`
	Markdown   bool            `json:"markdown"`
	Filename   string          `json:"filename"`
	Email      string          `json:"email"`
	Call       string          `json:"call"`
	Cache      string          `json:"cache"`
	Firebase   string          `json:"firebase"`
	Delay      string          `json:"delay"`
}

// parseParams fills the message from headers and the query string.
func parseParams(r *http.Request, m *Message) error {
	var err error
	m.Title = param(r, "title")
	m.Text = strings.ReplaceAll(param(r, "message"), `\n`, "\n")
	if m.Priority, err = ParsePriority(param(r, "priority")); err != nil {
		return err
	}
	m.Tags = splitTags(param(r, "tags"))
	m.Delay = param(r, "delay")
	m.Actions = param(r, "actions")
	m.Click = param(r, "click")
	m.Icon = param(r, "icon")
	m.Attach = param(r, "attach")
	m.Filename = param(r, "filename")
	m.Email = param(r, "email")
	m.Call = param(r, "call")
	m.Cache = param(r, "cache")
	m.Firebase = param(r, "firebase")
	m.PollID = param(r, "poll-id")
	if v := param(r, "sequence-id"); v != "" {
		m.SequenceID = v
	}
	m.Markdown = truthy(param(r, "markdown")) || strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "text/markdown")
	m.UnifiedPush = truthy(param(r, "unifiedpush"))
	if t := param(r, "template"); t != "" && !falsy(t) {
		m.Template = t
	}
	return nil
}

// ParseRequest builds a Message from a publish request to /<topic>. The topic and any
// sequence ID come from the path and are set by the caller.
func ParseRequest(r *http.Request, body []byte, m *Message) error {
	if err := parseParams(r, m); err != nil {
		return err
	}
	switch {
	case m.UnifiedPush || m.Template != "":
		// The body is a payload ntfy interprets itself; leave it untouched.
		m.Body, m.BodyOpaque = body, true
	case m.Filename != "" && m.Attach == "":
		if len(body) > 0 {
			m.Body, m.Upload = body, true
		}
	case m.Attach != "" || (utf8.Valid(body) && len(body) <= messageLimit):
		if !utf8.Valid(body) {
			return fmt.Errorf("the message body is not valid UTF-8")
		}
		if text := strings.TrimSpace(string(body)); text != "" {
			m.Text = text
		}
	default:
		m.Body, m.Upload = body, true
	}
	return nil
}

// ParseJSON builds a Message from ntfy's JSON publishing format. Headers and query
// parameters still apply where the JSON leaves a field empty.
func ParseJSON(r *http.Request, body []byte, m *Message) error {
	var j jsonMessage
	if err := json.Unmarshal(body, &j); err != nil {
		return fmt.Errorf("the request body is not valid JSON: %v", err)
	}
	if j.Topic == "" {
		return fmt.Errorf(`the JSON body needs a "topic"`)
	}
	if j.Priority < 0 || j.Priority > 5 {
		return fmt.Errorf("invalid priority %d: use 1 to 5", j.Priority)
	}
	if err := parseParams(r, m); err != nil {
		return err
	}
	m.Topic = j.Topic
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&m.SequenceID, j.SequenceID)
	set(&m.Title, j.Title)
	set(&m.Text, j.Message)
	set(&m.Click, j.Click)
	set(&m.Icon, j.Icon)
	set(&m.Attach, j.Attach)
	set(&m.Filename, j.Filename)
	set(&m.Email, j.Email)
	set(&m.Call, j.Call)
	set(&m.Cache, j.Cache)
	set(&m.Firebase, j.Firebase)
	set(&m.Delay, j.Delay)
	if j.Priority != 0 {
		m.Priority = j.Priority
	}
	if len(j.Tags) > 0 {
		m.Tags = nil
		for _, t := range j.Tags {
			m.Tags = append(m.Tags, splitTags(t)...)
		}
	}
	if actions := strings.TrimSpace(string(j.Actions)); actions != "" && actions != "null" && actions != "[]" {
		m.Actions = actions
	}
	if j.Markdown {
		m.Markdown = true
	}
	// In this format the body is the JSON envelope, never a payload of its own.
	m.UnifiedPush, m.Template = false, ""
	return nil
}

// Features lists the optional ntfy features this message uses.
func (m *Message) Features() []string {
	var out []string
	add := func(on bool, name string) {
		if on {
			out = append(out, name)
		}
	}
	add(m.Upload, FeatUpload)
	add(m.Attach != "", FeatAttachURL)
	add(m.Actions != "", FeatActions)
	add(m.Click != "", FeatClick)
	add(m.Icon != "", FeatIcon)
	add(m.Email != "", FeatEmail)
	add(m.Call != "" && !falsy(m.Call), FeatCall)
	add(m.Delay != "", FeatDelay)
	add(m.Markdown, FeatMarkdown)
	add(m.Template != "", FeatTemplate)
	add(len(m.Tags) > 0, FeatTags)
	add(m.UnifiedPush, FeatUnifiedPush)
	add(falsy(m.Cache), FeatNoCache)
	add(falsy(m.Firebase), FeatNoFirebase)
	add(m.SequenceID != "", FeatSequence)
	return out
}

// Strip removes a feature from the message. It reports false for features that cannot be
// removed without changing what the message is.
func (m *Message) Strip(feature string) bool {
	switch feature {
	case FeatAttachURL:
		m.Attach = ""
		if !m.Upload {
			m.Filename = ""
		}
	case FeatActions:
		m.Actions = ""
	case FeatClick:
		m.Click = ""
	case FeatIcon:
		m.Icon = ""
	case FeatEmail:
		m.Email = ""
	case FeatCall:
		m.Call = ""
	case FeatDelay:
		m.Delay = ""
	case FeatMarkdown:
		m.Markdown = false
	case FeatTags:
		m.Tags = nil
	case FeatNoCache:
		m.Cache = ""
	case FeatNoFirebase:
		m.Firebase = ""
	default:
		return false
	}
	return true
}

// AttachmentSize is the size of an uploaded attachment, or 0.
func (m *Message) AttachmentSize() int {
	if m.Upload {
		return len(m.Body)
	}
	return 0
}

// headerValue makes a value safe for an HTTP header. ntfy decodes RFC 2047 words, which is
// how non-ASCII text and line breaks survive.
func headerValue(v string) string {
	return mime.BEncoding.Encode("UTF-8", v)
}

// Render returns the method, path, headers and body to send to ntfy.
func (m *Message) Render() (method, path string, header http.Header, body []byte) {
	header = http.Header{}
	if m.Control != "" {
		path = "/" + m.Topic + "/" + m.SequenceID
		if m.Control == "delete" {
			return http.MethodDelete, path, header, nil
		}
		return http.MethodPut, path + "/clear", header, nil
	}
	set := func(name, v string) {
		if v != "" {
			header.Set(name, headerValue(v))
		}
	}
	set("X-Title", m.Title)
	if m.Priority != 0 {
		header.Set("X-Priority", strconv.Itoa(m.Priority))
	}
	set("X-Tags", strings.Join(m.Tags, ","))
	set("X-Delay", m.Delay)
	set("X-Actions", m.Actions)
	set("X-Click", m.Click)
	set("X-Icon", m.Icon)
	set("X-Attach", m.Attach)
	set("X-Filename", m.Filename)
	set("X-Email", m.Email)
	set("X-Call", m.Call)
	set("X-Cache", m.Cache)
	set("X-Firebase", m.Firebase)
	set("X-Poll-ID", m.PollID)
	set("X-Sequence-ID", m.SequenceID)
	set("X-Template", m.Template)
	if m.Markdown {
		header.Set("X-Markdown", "yes")
	}
	if m.UnifiedPush {
		header.Set("X-UnifiedPush", "1")
	}
	if m.Upload || m.BodyOpaque {
		set("X-Message", m.Text)
		body = m.Body
	} else {
		body = []byte(m.Text)
	}
	return http.MethodPost, "/" + m.Topic, header, body
}
