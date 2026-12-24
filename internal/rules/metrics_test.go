// Tests of what automations report.

package rules

import "testing"

// TestActionNamesAreAFewWords checks that the name of a connected tool, which has an address in it, never becomes a
// tag.
func TestActionNamesAreAFewWords(t *testing.T) {
	for tool, want := range map[string]string{"slack-post:1.0.0@default": "slack-post", "log:1.0.0@default": "log",
		"mcp https://example.com/mcp create_issue": "connected-tool", "webhook": "connected-tool"} {
		if got := actionName(tool); got != want {
			t.Errorf("%s is reported as %s, want %s", tool, got, want)
		}
	}
}
