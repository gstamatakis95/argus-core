// Tests of the names an export makes from labels.

package registry

import "testing"

// TestSlug checks that labels of any alphabet keep a name of their own.
func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Support ticket (open)": "Support_ticket_open", "Πελάτης": "Πελάτης",
		"Αριθμός τιμολογίου": "Αριθμός_τιμολογίου", "Café-bar": "Café_bar"} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}
