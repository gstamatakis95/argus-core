// Package offline takes every model away from a test, whatever the machine it runs on has configured. No test may reach
// a real provider.
package offline

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// prefixes start the names of the variables that can configure a provider.
var prefixes = []string{"ANTHROPIC_", "OPENAI_", "AWS_", "ARGUS_ANTHROPIC_", "ARGUS_OPENAI_", "ARGUS_BEDROCK_",
	"ARGUS_HTTP_LLM_", "ARGUS_LLM_"}

// Models clears the variables that can configure a provider for the length of the test.
func Models(t testing.TB) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
			t.Setenv(k, "")
		}
	}
}
