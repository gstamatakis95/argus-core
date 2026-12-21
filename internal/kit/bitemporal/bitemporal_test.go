// Tests for the time-axis helpers, mirroring the cases of the Python module they replace.

package bitemporal

import "testing"

// TestNormTime checks dates, months, years, instants and the empty spellings.
func TestNormTime(t *testing.T) {
	cases := map[string]string{"2026-03-03": "2026-03-03", "2026-03": "2026-03-01", "2026": "2026-01-01",
		"now": "", "": "", "2026-03-03T10:00:00Z": "2026-03-03T10:00:00.000000+00:00",
		"2026-03-03 10:00:00":       "2026-03-03T10:00:00.000000+00:00",
		"2026-03-03T12:00:00+02:00": "2026-03-03T10:00:00.000000+00:00"}
	for in, want := range cases {
		got, err := NormTime(in)
		if err != nil || got != want {
			t.Errorf("NormTime(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormTime("2026-13-40"); err == nil {
		t.Error("an impossible date must fail")
	}
}

// TestIntervals checks containment, overlap, Allen relations and coalescing.
func TestIntervals(t *testing.T) {
	if !Contains("2026-01-01", "", "2026-05-05") || Contains("2026-01-01", "2026-02-01", "2026-02-01") {
		t.Error("Contains is half open")
	}
	if Overlaps("2026-01-01", "2026-02-01", "2026-02-01", "") {
		t.Error("touching intervals do not overlap")
	}
	rel := map[string][4]string{"before": {"1", "2", "3", "4"}, "meets": {"1", "2", "2", "4"},
		"during": {"2", "3", "1", "4"}, "equals": {"1", "2", "1", "2"}, "overlaps": {"1", "3", "2", "4"},
		"started_by": {"1", "4", "1", "2"}, "finishes": {"2", "4", "1", "4"}}
	for want, iv := range rel {
		if got := Allen(iv[0], iv[1], iv[2], iv[3]); got != want {
			t.Errorf("Allen%v = %s, want %s", iv, got, want)
		}
	}
	got := Coalesce([]Interval{{"3", "5"}, {"1", "3"}, {"7", ""}})
	if len(got) != 2 || got[0] != (Interval{"1", "5"}) || got[1] != (Interval{"7", ""}) {
		t.Errorf("Coalesce = %v", got)
	}
}
