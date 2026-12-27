// Tests of when two spellings are one value.

package textutil

import "testing"

// TestValueKey checks which spellings are one value, and which signs make two of them.
func TestValueKey(t *testing.T) {
	for _, p := range [][2]string{{"ISO 27001", "ISO-27001"}, {"SOC 2", "SOC-2"}, {"Q1 2025", "Q1, 2025"},
		{"10–20 seats", "10-20 seats"}, {"1,500,000", "1500000"}, {"5 %", "5%"}, {"$ 100", "$100"}, {"10 km", "10km"},
		{"A–", "A-"}} {
		if a, b := ValueKey(p[0]), ValueKey(p[1]); a != b {
			t.Errorf("%s and %s are %q and %q", p[0], p[1], a, b)
		}
	}
	for _, p := range [][2]string{{"10-20", "1020"}, {"10 20", "1020"}, {"-5", "5"}, {"2e-5 mol", "2e5 mol"},
		{"1.5%", "15%"}, {"A-", "A"}, {"1,5", "15"}, {"10-K", "10K"}} {
		if a, b := ValueKey(p[0]), ValueKey(p[1]); a == b {
			t.Errorf("%s and %s are both %q", p[0], p[1], a)
		}
	}
}
