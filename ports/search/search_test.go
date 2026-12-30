// Tests of the time bounds of a search: every way to write a moment finds the same documents.

package search

import (
	"testing"
)

// TestNormWritesTimesAsTheyAreStored checks each form of a bound, and that dates that no calendar has are refused.
func TestNormWritesTimesAsTheyAreStored(t *testing.T) {
	for given, want := range map[string]string{"": "", "2024": "2024-01-01", "2024-03": "2024-03-01",
		" 2024-03-02 ": "2024-03-02", "2024-03-01T23:00:00-05:00": "2024-03-02T04:00:00.000000+00:00",
		"2024-03-01T10:00:00Z": "2024-03-01T10:00:00.000000+00:00",
		"2024-03-01 10:00":     "2024-03-01T10:00:00.000000+00:00",
		"2024-03-02T00:00:00Z": "2024-03-02"} {
		w, err := When{ValidAt: given, TxTo: given}.Norm()
		if err != nil || w.ValidAt != want || w.TxTo != want || w.ValidTo != "" {
			t.Errorf("%q: %+v %v, want %q", given, w, err, want)
		}
	}
	for _, given := range []string{"soon", "now", "2024-13", "2024-02-30", "0000-01-01", "2024-03-02T25:00:00Z",
		"9999-12-31T23:59:00-05:00"} {
		if w, err := (When{TxAt: given}).Norm(); err == nil {
			t.Errorf("%q: %+v", given, w)
		}
	}
}

// TestHoldsComparesMoments tests bounds in other forms than the documents have them.
func TestHoldsComparesMoments(t *testing.T) {
	const ten = "2024-03-01T10:00:00.000000+00:00"
	for name, c := range map[string]struct {
		w    When
		d    Doc
		want bool
	}{
		"another zone": {When{ValidAt: "2024-03-01T23:00:00-05:00"}, Doc{"valid_from": "2024-03-02"}, true},
		"a month":      {When{ValidAt: "2024-03"}, Doc{"valid_from": "2024-03-01"}, true},
		"the instant":  {When{ValidAt: "2024-03-01T10:00:00Z"}, Doc{"valid_from": ten}, true},
		"with an offset": {When{ValidAt: "2024-03-01T10:00:00+00:00"},
			Doc{"valid_from": ten, "valid_to": "2024-03-02"}, true},
		"the end":    {When{ValidAt: "2024-03-01T12:00:00+02:00"}, Doc{"valid_to": ten}, false},
		"a midnight": {When{TxAt: "2024-03-02"}, Doc{"tx_from": "2024-03-02T00:00:00.000000+00:00"}, true},
		"a period ends as it starts": {When{ValidFrom: "2024-02", ValidTo: "2024-03"},
			Doc{"valid_from": "2024-03-01"}, false},
		"no end": {When{ValidAt: "9999-12-31"}, Doc{"valid_from": "2024-03-01"}, true},
	} {
		w, err := c.w.Norm()
		if err != nil || w.Holds(c.d) != c.want {
			t.Errorf("%s: %+v on %v is %v, %v", name, w, c.d, !c.want, err)
		}
	}
}
