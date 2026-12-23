// Tests of the datatypes: which texts have the same value, and the order of dates outside the years 1 to 9999.

package xsd

import (
	"strings"
	"testing"
)

// TestValue compares pairs of literals by value.
func TestValue(t *testing.T) {
	for _, c := range []struct {
		aType, a, bType, b string
		same               bool
	}{
		{"integer", "1", "integer", "01", true},
		{"integer", "1", "int", "+1", true},
		{"integer", "1", "decimal", "1.00", true},
		{"decimal", ".5", "decimal", "0.50", true},
		{"integer", "1", "integer", "2", false},
		{"integer", "1", "double", "1", false},
		{"double", "1e2", "double", "100.0", true},
		{"double", "-0", "double", "0", true},
		{"float", "0.1", "float", "0.10000000149", true},
		{"boolean", "1", "boolean", "true", true},
		{"boolean", "0", "boolean", "true", false},
		{"dateTime", "2020-01-01T00:00:00Z", "dateTime", "2020-01-01T02:00:00.0+02:00", true},
		{"dateTime", "2020-01-01T00:00:00Z", "dateTime", "2020-01-01T00:00:00", false},
		{"dateTime", "2019-12-31T24:00:00", "dateTime", "2020-01-01T00:00:00", true},
		{"dateTimeStamp", "2020-01-01T00:00:00Z", "dateTime", "2020-01-01T00:00:00Z", true},
		{"date", "2020-01-01Z", "date", "2020-01-01+00:00", true},
		{"date", "2020-01-01", "dateTime", "2020-01-01T00:00:00", false},
	} {
		x, okX := Value(c.aType, c.a)
		y, okY := Value(c.bType, c.b)
		if !okX || !okY || (x == y) != c.same {
			t.Errorf("%s %q is %q, %s %q is %q, the same: want %v", c.aType, c.a, x, c.bType, c.b, y, c.same)
		}
	}
	for _, text := range []string{"integer 1.0", "boolean yes", "decimal 1e3", "string 1", "date 2021-02-29"} {
		kind, v, _ := strings.Cut(text, " ")
		if got, ok := Value(kind, v); ok {
			t.Errorf("%s has the value %q", text, got)
		}
	}
}

// TestTimeOrder reads dates in their order, from long before year 1 to long after year 9999.
func TestTimeOrder(t *testing.T) {
	days := []string{"-123456789012345678901-01-01", "-0401-02-28", "-0044-03-15", "0000-02-29", "0001-01-01",
		"1969-12-31", "2000-02-29", "2020-01-01", "9999-12-31", "12020-01-01", "123456789012345678901-01-01"}
	for i := 1; i < len(days); i++ {
		x, _, okX := Time("date", days[i-1])
		y, _, okY := Time("date", days[i])
		if !okX || !okY || x.Cmp(y) >= 0 {
			t.Errorf("%s does not come before %s", days[i-1], days[i])
		}
	}
	for _, bad := range []string{"02020-01-01", "202-01-01", "2020-13-01", "2021-02-29", "1900-02-29", "2020-1-1",
		"2020-01-01+15:00", "+2020-01-01"} {
		if _, _, ok := Time("date", bad); ok {
			t.Errorf("%s is no date", bad)
		}
	}
	for _, bad := range []string{"2020-01-01T24:00:01", "2020-01-01T24:00:00.5", "2020-01-01T10:00:00,5",
		"2020-01-01T25:00:00", "2020-01-01"} {
		if _, _, ok := Time("dateTime", bad); ok {
			t.Errorf("%s is no moment", bad)
		}
	}
}
