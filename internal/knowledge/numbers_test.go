// Tests of the numbers in names, which keep alike names apart.

package knowledge

import "testing"

// TestNumbersKeepNamesApart compares names that differ in little but a number, and names without one.
func TestNumbersKeepNamesApart(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Artemis II", "Artemis III", false}, {"Artemis IV", "Artemis V", false}, {"Artemis XIV", "Artemis XV", false},
		{"TCK-1041", "TCK-1042", false}, {"Artemis II", "artemis program II", true}, {"Mix", "Six", true},
		{"Vitamin C", "Vitamin D", true}, {"Olivia Novak", "Olivia Nowak", true},
	} {
		if SameNumbers(c.a, c.b) != c.same {
			t.Errorf("%s and %s", c.a, c.b)
		}
	}
	if s, why := nameEvidence("Artemis II", "Artemis III"); s != 0 {
		t.Errorf("two missions look like one: %v, %s", s, why)
	}
	if s, _ := nameEvidence("Olivia Novak", "Olivia Nowak"); s == 0 {
		t.Error("a slip of the pen no longer counts")
	}
}
