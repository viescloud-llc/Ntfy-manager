package publish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"ntfy-manager/internal/store"
)

// Rule types.
const (
	RuleRateLimit   = "rate_limit"
	RuleMaxPriority = "max_priority"
	RuleSizeLimit   = "size_limit"
	RuleFeatures    = "features"
	RuleTimeWindow  = "time_window"
	RuleContent     = "content_filter"
	RuleIPAllowlist = "ip_allowlist"
	RuleDedupe      = "dedupe"
)

type rateLimitConfig struct {
	Limit         int    `json:"limit"`
	WindowSeconds int    `json:"window_seconds"`
	Scope         string `json:"scope"` // publisher | topic | publisher_topic
}

type maxPriorityConfig struct {
	Max  int    `json:"max"`
	Mode string `json:"mode"` // reject | clamp
}

type sizeLimitConfig struct {
	MaxMessageBytes    int `json:"max_message_bytes"`
	MaxTitleBytes      int `json:"max_title_bytes"`
	MaxAttachmentBytes int `json:"max_attachment_bytes"`
}

type featuresConfig struct {
	Deny []string `json:"deny"`
	Mode string   `json:"mode"` // reject | strip
}

type timeWindowConfig struct {
	Timezone string `json:"timezone"`
	Days     []int  `json:"days"`  // 0 = Sunday; empty means every day
	Start    string `json:"start"` // HH:MM
	End      string `json:"end"`   // HH:MM; earlier than Start means the window crosses midnight
	Mode     string `json:"mode"`  // allow (publish only inside) | deny (no publishing inside)
}

type contentConfig struct {
	Patterns        []string `json:"patterns"`
	Fields          []string `json:"fields"` // title | message | tags
	Mode            string   `json:"mode"`   // deny (reject on match) | require (reject without a match)
	CaseInsensitive bool     `json:"case_insensitive"`
}

type ipAllowlistConfig struct {
	CIDRs []string `json:"cidrs"`
}

type dedupeConfig struct {
	WindowSeconds int `json:"window_seconds"`
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

func parseClock(v string) (int, error) {
	t, err := time.Parse("15:04", v)
	if err != nil {
		return 0, fmt.Errorf("time %q must look like 09:30", v)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func parsePrefixes(cidrs []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, c := range cidrs {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if p, err := netip.ParsePrefix(c); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(c)
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or CIDR range", c)
		}
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func compilePatterns(c contentConfig) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, p := range c.Patterns {
		if p == "" {
			continue
		}
		if c.CaseInsensitive {
			p = "(?i)" + p
		}
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("pattern %q is not a valid regular expression: %v", p, err)
		}
		out = append(out, re)
	}
	return out, nil
}

// ValidateRule checks a rule's configuration before it is saved.
func ValidateRule(ruleType string, raw json.RawMessage) error {
	switch ruleType {
	case RuleRateLimit:
		c, err := decode[rateLimitConfig](raw)
		if err != nil {
			return err
		}
		if c.Limit < 0 || c.WindowSeconds < 1 {
			return fmt.Errorf("rate limit needs a limit of 0 or more and a window of at least 1 second")
		}
		if c.WindowSeconds > 366*24*3600 {
			return fmt.Errorf("the window cannot be longer than a year")
		}
		if c.Scope != "publisher" && c.Scope != "topic" && c.Scope != "publisher_topic" {
			return fmt.Errorf("scope must be publisher, topic or publisher_topic")
		}
	case RuleMaxPriority:
		c, err := decode[maxPriorityConfig](raw)
		if err != nil {
			return err
		}
		if c.Max < 1 || c.Max > 5 {
			return fmt.Errorf("max priority must be between 1 and 5")
		}
		if c.Mode != "reject" && c.Mode != "clamp" {
			return fmt.Errorf("mode must be reject or clamp")
		}
	case RuleSizeLimit:
		c, err := decode[sizeLimitConfig](raw)
		if err != nil {
			return err
		}
		if c.MaxMessageBytes < 0 || c.MaxTitleBytes < 0 || c.MaxAttachmentBytes < 0 {
			return fmt.Errorf("size limits cannot be negative")
		}
		if c.MaxMessageBytes == 0 && c.MaxTitleBytes == 0 && c.MaxAttachmentBytes == 0 {
			return fmt.Errorf("set at least one size limit")
		}
	case RuleFeatures:
		c, err := decode[featuresConfig](raw)
		if err != nil {
			return err
		}
		if len(c.Deny) == 0 {
			return fmt.Errorf("choose at least one feature to deny")
		}
		known := map[string]bool{}
		for _, f := range AllFeatures {
			known[f] = true
		}
		for _, f := range c.Deny {
			if !known[f] {
				return fmt.Errorf("unknown feature %q", f)
			}
		}
		if c.Mode != "reject" && c.Mode != "strip" {
			return fmt.Errorf("mode must be reject or strip")
		}
	case RuleTimeWindow:
		c, err := decode[timeWindowConfig](raw)
		if err != nil {
			return err
		}
		if _, err := time.LoadLocation(c.Timezone); err != nil {
			return fmt.Errorf("unknown timezone %q", c.Timezone)
		}
		start, err := parseClock(c.Start)
		if err != nil {
			return err
		}
		end, err := parseClock(c.End)
		if err != nil {
			return err
		}
		if start == end {
			return fmt.Errorf("start and end must differ")
		}
		for _, d := range c.Days {
			if d < 0 || d > 6 {
				return fmt.Errorf("days are numbered 0 (Sunday) to 6 (Saturday)")
			}
		}
		if c.Mode != "allow" && c.Mode != "deny" {
			return fmt.Errorf("mode must be allow or deny")
		}
	case RuleContent:
		c, err := decode[contentConfig](raw)
		if err != nil {
			return err
		}
		res, err := compilePatterns(c)
		if err != nil {
			return err
		}
		if len(res) == 0 {
			return fmt.Errorf("add at least one pattern")
		}
		if len(c.Fields) == 0 {
			return fmt.Errorf("choose at least one field to check")
		}
		for _, f := range c.Fields {
			if f != "title" && f != "message" && f != "tags" {
				return fmt.Errorf("fields can be title, message or tags")
			}
		}
		if c.Mode != "deny" && c.Mode != "require" {
			return fmt.Errorf("mode must be deny or require")
		}
	case RuleIPAllowlist:
		c, err := decode[ipAllowlistConfig](raw)
		if err != nil {
			return err
		}
		p, err := parsePrefixes(c.CIDRs)
		if err != nil {
			return err
		}
		if len(p) == 0 {
			return fmt.Errorf("add at least one IP address or CIDR range")
		}
	case RuleDedupe:
		c, err := decode[dedupeConfig](raw)
		if err != nil {
			return err
		}
		if c.WindowSeconds < 1 || c.WindowSeconds > 24*3600 {
			return fmt.Errorf("the duplicate window must be between 1 second and 24 hours")
		}
	default:
		return fmt.Errorf("unknown rule type %q", ruleType)
	}
	return nil
}

// Env is the context a message is judged in.
type Env struct {
	PublisherID string
	TopicID     string
	IP          string
	Now         time.Time
}

// Decision is the outcome of evaluating the rules.
type Decision struct {
	Rejected bool
	Status   int
	RuleID   string
	RuleName string
	Reason   string
	// Changes describes how rules altered the message.
	Changes []string
	// dedupe keys to remember once the message is delivered
	seen []dedupeKey
}

type dedupeKey struct {
	key    string
	expiry time.Time
}

// Counter counts delivered messages, for rate limits.
type Counter interface {
	CountDelivered(ctx context.Context, publisherID, topicID string, since time.Time) (int, error)
}

// Engine evaluates publishing rules.
type Engine struct {
	Counter Counter

	mu   sync.Mutex
	seen map[string]time.Time
}

func NewEngine(c Counter) *Engine {
	return &Engine{Counter: c, seen: map[string]time.Time{}}
}

func (d *Decision) reject(r store.Rule, status int, format string, args ...any) {
	d.Rejected, d.Status, d.RuleID, d.RuleName = true, status, r.ID, r.Name
	d.Reason = fmt.Sprintf(format, args...)
}

// Evaluate applies the rules in order. The first rejection wins; rules that only adjust the
// message (clamp, strip) change m and are listed in Decision.Changes.
func (e *Engine) Evaluate(ctx context.Context, rules []store.Rule, m *Message, env Env) Decision {
	var d Decision
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if err := e.apply(ctx, r, m, env, &d); err != nil {
			// A rule that cannot be evaluated must not silently let messages through.
			d.reject(r, http.StatusInternalServerError, "rule could not be evaluated: %v", err)
		}
		if d.Rejected {
			return d
		}
	}
	return d
}

// Commit records a delivered message for duplicate suppression.
func (e *Engine) Commit(d Decision) {
	if len(d.seen) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if len(e.seen) > 10000 {
		for k, exp := range e.seen {
			if exp.Before(now) {
				delete(e.seen, k)
			}
		}
	}
	for _, k := range d.seen {
		e.seen[k.key] = k.expiry
	}
}

func (e *Engine) apply(ctx context.Context, r store.Rule, m *Message, env Env, d *Decision) error {
	control := m.Control != ""
	switch r.Type {
	case RuleRateLimit:
		c, err := decode[rateLimitConfig](r.Config)
		if err != nil {
			return err
		}
		pub, topic := env.PublisherID, env.TopicID
		switch c.Scope {
		case "publisher":
			topic = ""
		case "topic":
			pub = ""
		}
		n, err := e.Counter.CountDelivered(ctx, pub, topic, env.Now.Add(-time.Duration(c.WindowSeconds)*time.Second))
		if err != nil {
			return err
		}
		if n >= c.Limit {
			d.reject(r, http.StatusTooManyRequests, "rate limit reached: %d messages per %s", c.Limit, (time.Duration(c.WindowSeconds) * time.Second).String())
		}

	case RuleMaxPriority:
		if control {
			return nil
		}
		c, err := decode[maxPriorityConfig](r.Config)
		if err != nil {
			return err
		}
		prio := m.Priority
		if prio == 0 {
			prio = 3
		}
		if prio > c.Max {
			if c.Mode == "clamp" {
				m.Priority = c.Max
				d.Changes = append(d.Changes, fmt.Sprintf("priority lowered from %d to %d by rule %q", prio, c.Max, r.Name))
			} else {
				d.reject(r, http.StatusForbidden, "priority %d is above the allowed maximum of %d", prio, c.Max)
			}
		}

	case RuleSizeLimit:
		if control {
			return nil
		}
		c, err := decode[sizeLimitConfig](r.Config)
		if err != nil {
			return err
		}
		switch {
		case c.MaxMessageBytes > 0 && len(m.Text) > c.MaxMessageBytes:
			d.reject(r, http.StatusRequestEntityTooLarge, "message is %d bytes; the limit is %d", len(m.Text), c.MaxMessageBytes)
		case c.MaxMessageBytes > 0 && m.BodyOpaque && len(m.Body) > c.MaxMessageBytes:
			d.reject(r, http.StatusRequestEntityTooLarge, "body is %d bytes; the limit is %d", len(m.Body), c.MaxMessageBytes)
		case c.MaxTitleBytes > 0 && len(m.Title) > c.MaxTitleBytes:
			d.reject(r, http.StatusRequestEntityTooLarge, "title is %d bytes; the limit is %d", len(m.Title), c.MaxTitleBytes)
		case c.MaxAttachmentBytes > 0 && m.AttachmentSize() > c.MaxAttachmentBytes:
			d.reject(r, http.StatusRequestEntityTooLarge, "attachment is %d bytes; the limit is %d", m.AttachmentSize(), c.MaxAttachmentBytes)
		}

	case RuleFeatures:
		if control {
			return nil
		}
		c, err := decode[featuresConfig](r.Config)
		if err != nil {
			return err
		}
		denied := map[string]bool{}
		for _, f := range c.Deny {
			denied[f] = true
		}
		for _, f := range m.Features() {
			if !denied[f] {
				continue
			}
			if c.Mode == "strip" && m.Strip(f) {
				d.Changes = append(d.Changes, fmt.Sprintf("%s removed by rule %q", f, r.Name))
				continue
			}
			d.reject(r, http.StatusForbidden, "this publisher may not use %s here", strings.ReplaceAll(f, "_", " "))
			return nil
		}

	case RuleTimeWindow:
		c, err := decode[timeWindowConfig](r.Config)
		if err != nil {
			return err
		}
		inside, err := inWindow(c, env.Now)
		if err != nil {
			return err
		}
		if c.Mode == "allow" && !inside {
			d.reject(r, http.StatusForbidden, "publishing is only allowed between %s and %s (%s)", c.Start, c.End, c.Timezone)
		} else if c.Mode == "deny" && inside {
			d.reject(r, http.StatusForbidden, "publishing is not allowed between %s and %s (%s)", c.Start, c.End, c.Timezone)
		}

	case RuleContent:
		if control || m.UnifiedPush {
			return nil
		}
		c, err := decode[contentConfig](r.Config)
		if err != nil {
			return err
		}
		res, err := compilePatterns(c)
		if err != nil {
			return err
		}
		var parts []string
		for _, f := range c.Fields {
			switch f {
			case "title":
				parts = append(parts, m.Title)
			case "message":
				parts = append(parts, m.Text)
				if m.Template != "" {
					parts = append(parts, string(m.Body))
				}
			case "tags":
				parts = append(parts, m.Tags...)
			}
		}
		matched := false
		for _, re := range res {
			for _, p := range parts {
				if re.MatchString(p) {
					matched = true
				}
			}
		}
		if c.Mode == "deny" && matched {
			d.reject(r, http.StatusForbidden, "the message content is not allowed")
		} else if c.Mode == "require" && !matched {
			d.reject(r, http.StatusForbidden, "the message content does not match what is required here")
		}

	case RuleIPAllowlist:
		c, err := decode[ipAllowlistConfig](r.Config)
		if err != nil {
			return err
		}
		prefixes, err := parsePrefixes(c.CIDRs)
		if err != nil {
			return err
		}
		addr, err := netip.ParseAddr(env.IP)
		if err != nil {
			d.reject(r, http.StatusForbidden, "the source address could not be determined")
			return nil
		}
		addr = addr.Unmap()
		for _, p := range prefixes {
			if p.Contains(addr) {
				return nil
			}
		}
		d.reject(r, http.StatusForbidden, "publishing is not allowed from %s", addr)

	case RuleDedupe:
		if control || m.SequenceID != "" {
			return nil // updates to an existing notification repeat on purpose
		}
		c, err := decode[dedupeConfig](r.Config)
		if err != nil {
			return err
		}
		h := sha256.New()
		for _, p := range []string{r.ID, env.PublisherID, env.TopicID, m.Title, m.Text} {
			fmt.Fprintf(h, "%d:%s|", len(p), p)
		}
		h.Write(m.Body)
		key := string(h.Sum(nil))
		e.mu.Lock()
		exp, dup := e.seen[key]
		e.mu.Unlock()
		if dup && exp.After(env.Now) {
			d.reject(r, http.StatusConflict, "duplicate of a message sent in the last %s", (time.Duration(c.WindowSeconds) * time.Second).String())
			return nil
		}
		d.seen = append(d.seen, dedupeKey{key: key, expiry: env.Now.Add(time.Duration(c.WindowSeconds) * time.Second)})

	default:
		return fmt.Errorf("unknown rule type %q", r.Type)
	}
	return nil
}

// inWindow reports whether now falls inside the rule's daily window. For a window that
// crosses midnight, the part after midnight belongs to the day it started on.
func inWindow(c timeWindowConfig, now time.Time) (bool, error) {
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return false, err
	}
	start, err := parseClock(c.Start)
	if err != nil {
		return false, err
	}
	end, err := parseClock(c.End)
	if err != nil {
		return false, err
	}
	local := now.In(loc)
	minute := local.Hour()*60 + local.Minute()
	day := int(local.Weekday())
	dayOK := func(d int) bool {
		if len(c.Days) == 0 {
			return true
		}
		for _, x := range c.Days {
			if x == d {
				return true
			}
		}
		return false
	}
	if start < end {
		return minute >= start && minute < end && dayOK(day), nil
	}
	if minute >= start {
		return dayOK(day), nil
	}
	if minute < end {
		return dayOK((day + 6) % 7), nil
	}
	return false, nil
}
