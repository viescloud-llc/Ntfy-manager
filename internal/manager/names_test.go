package manager

import (
	"strings"
	"testing"
)

func TestGenerateTopicName(t *testing.T) {
	a, b := GenerateTopicName("Server Alerts (prod)!"), GenerateTopicName("Server Alerts (prod)!")
	if !strings.HasPrefix(a, "server-alerts-prod-") {
		t.Errorf("the readable prefix is missing: %q", a)
	}
	if a == b {
		t.Error("two generated names must differ")
	}
	for _, name := range []string{a, GenerateTopicName(""), GenerateTopicName("日本語"), GenerateTopicName(strings.Repeat("long name ", 20))} {
		if !ValidTopicName(name) {
			t.Errorf("ntfy would refuse the generated name %q", name)
		}
	}
}

func TestValidTopicName(t *testing.T) {
	for name, want := range map[string]bool{"alerts": true, "a-b_C9": true, "": false, "with space": false, "wild*": false,
		"v1": false, "docs": false, strings.Repeat("a", 64): true, strings.Repeat("a", 65): false} {
		if got := ValidTopicName(name); got != want {
			t.Errorf("%q: got %v, want %v", name, got, want)
		}
	}
}
