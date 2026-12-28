package publish

import (
	"fmt"
	"regexp"
	"strings"

	"ntfy-manager/internal/store"
)

// Sender modes.
const (
	SenderHidden      = "hidden"
	SenderTag         = "tag"
	SenderTitlePrefix = "title_prefix"
	SenderTitleSuffix = "title_suffix"
	SenderBodyHeader  = "body_header"
	SenderBodyFooter  = "body_footer"
	SenderCustom      = "custom"
)

// SenderModes lists the valid modes with the template each uses when none is given.
var SenderModes = map[string]string{
	SenderHidden:      "",
	SenderTag:         "{publisher}",
	SenderTitlePrefix: "[{publisher}] ",
	SenderTitleSuffix: " ({publisher})",
	SenderBodyHeader:  "From {publisher}:\n",
	SenderBodyFooter:  "\n\n— {publisher}",
	SenderCustom:      "",
}

// ValidateSender checks a sender setting. nil (inherit) is valid.
func ValidateSender(s *store.Sender) error {
	if s == nil {
		return nil
	}
	if _, ok := SenderModes[s.Mode]; !ok {
		return fmt.Errorf("unknown sender mode %q", s.Mode)
	}
	if len(s.Template)+len(s.Title)+len(s.Message)+len(s.Tag) > 2000 {
		return fmt.Errorf("sender templates are too long")
	}
	return nil
}

// ResolveSender picks the most specific setting: permission, then publisher, then topic, then the global default.
func ResolveSender(global store.Sender, topic, publisher, permission *store.Sender) store.Sender {
	for _, s := range []*store.Sender{permission, publisher, topic} {
		if s != nil && s.Mode != "" {
			return *s
		}
	}
	if global.Mode == "" {
		global.Mode = SenderHidden
	}
	return global
}

var tagUnsafe = regexp.MustCompile(`[^\p{L}\p{N}_.+-]+`)

// tagify makes text usable as a single ntfy tag.
func tagify(s string) string {
	return strings.Trim(tagUnsafe.ReplaceAllString(strings.TrimSpace(s), "-"), "-")
}

// ApplySender rewrites the message so subscribers can see who sent it. topicTitle is used as
// the title when the publisher sent none (empty to leave it unset). It returns what changed.
func ApplySender(m *Message, cfg store.Sender, publisher, topicName, topicTitle string) []string {
	var changes []string
	// UnifiedPush payloads are for an app, not a person, and may be encrypted.
	if m.UnifiedPush || m.Control != "" {
		return nil
	}
	if m.Title == "" && topicTitle != "" {
		m.Title = topicTitle
		changes = append(changes, "title set to topic name")
	}
	expand := func(tpl string) string {
		return strings.NewReplacer("{publisher}", publisher, "{topic}", topicName, "{title}", m.Title, "{message}", m.Text).Replace(tpl)
	}
	tpl := cfg.Template
	if tpl == "" {
		tpl = SenderModes[cfg.Mode]
	}
	addTag := func(tag string) {
		if tag = tagify(tag); tag == "" {
			return
		}
		for _, t := range m.Tags {
			if t == tag {
				return
			}
		}
		m.Tags = append(m.Tags, tag)
		changes = append(changes, "sender tag added")
	}
	switch cfg.Mode {
	case SenderTag:
		addTag(expand(tpl))
	case SenderTitlePrefix:
		m.Title = strings.TrimSpace(expand(tpl) + m.Title)
		changes = append(changes, "sender added to title")
	case SenderTitleSuffix:
		m.Title = strings.TrimSpace(m.Title + expand(tpl))
		changes = append(changes, "sender added to title")
	case SenderBodyHeader:
		m.Text = strings.TrimSpace(expand(tpl) + m.Text)
		changes = append(changes, "sender added to message")
	case SenderBodyFooter:
		m.Text = strings.TrimSpace(m.Text + expand(tpl))
		changes = append(changes, "sender added to message")
	case SenderCustom:
		// Expand every part from the original values before assigning any of them.
		title, text, tag := expand(cfg.Title), expand(cfg.Message), expand(cfg.Tag)
		if cfg.Title != "" {
			m.Title = strings.TrimSpace(title)
			changes = append(changes, "title rewritten")
		}
		if cfg.Message != "" {
			m.Text = strings.TrimSpace(text)
			changes = append(changes, "message rewritten")
		}
		if cfg.Tag != "" {
			addTag(tag)
		}
	}
	return changes
}
