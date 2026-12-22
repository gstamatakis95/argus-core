// Literals: whether their text fits their datatype, and how two of them compare.

package shacl

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

// kind groups datatypes that compare with each other.
type kind int

// The kinds. Zero is for datatypes without an order here.
const (
	_ kind = iota
	number
	float
	text
	truth
	moment
	day
	clock
)

// kinds gives the kind of every datatype that has an order.
var kinds = map[string]kind{"": text, rdf.XSD + "string": text, rdf.XSD + "decimal": number, rdf.XSD + "float": float,
	rdf.XSD + "double": float, rdf.XSD + "boolean": truth, rdf.XSD + "dateTime": moment,
	rdf.XSD + "dateTimeStamp": moment, rdf.XSD + "date": day, rdf.XSD + "time": clock}

// ranges gives the lowest and highest value of the whole-number datatypes. Empty means no limit.
var ranges = map[string][2]string{"integer": {}, "long": {"-9223372036854775808", "9223372036854775807"},
	"int": {"-2147483648", "2147483647"}, "short": {"-32768", "32767"}, "byte": {"-128", "127"},
	"nonNegativeInteger": {"0", ""}, "positiveInteger": {"1", ""}, "nonPositiveInteger": {"", "0"},
	"negativeInteger": {"", "-1"}, "unsignedLong": {"0", "18446744073709551615"}, "unsignedInt": {"0", "4294967295"},
	"unsignedShort": {"0", "65535"}, "unsignedByte": {"0", "255"}}

// zone is the optional time zone at the end of a date.
const zone = `(Z|[+-](0\d|1[0-3]):[0-5]\d|[+-]14:00)?$`

// forms are the texts of the datatypes that a pattern describes.
var forms = map[string]*regexp.Regexp{
	"decimal":    regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)$`),
	"float":      floatForm,
	"double":     floatForm,
	"boolean":    regexp.MustCompile(`^(true|false|1|0)$`),
	"gYear":      regexp.MustCompile(`^-?([1-9]\d{3,}|0\d{3})` + zone),
	"gYearMonth": regexp.MustCompile(`^-?([1-9]\d{3,}|0\d{3})-(0[1-9]|1[0-2])` + zone),
	"gMonth":     regexp.MustCompile(`^--(0[1-9]|1[0-2])` + zone),
	"gDay":       regexp.MustCompile(`^---(0[1-9]|[12]\d|3[01])` + zone),
	"gMonthDay":  regexp.MustCompile(`^--(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])` + zone),
	"duration": regexp.MustCompile(
		`^-?P((\d+Y)?(\d+M)?(\d+D)?)(T(\d+H)?(\d+M)?(\d+(\.\d+)?S)?)?$`),
	"hexBinary":     regexp.MustCompile(`^([0-9a-fA-F]{2})*$`),
	"dateTimeStamp": regexp.MustCompile(`(Z|[+-]\d\d:\d\d)$`),
	"language":      regexp.MustCompile(`^[a-zA-Z]{1,8}(-[a-zA-Z0-9]{1,8})*$`),
}

// floatForm is the text of a float or double.
var floatForm = regexp.MustCompile(`^([+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?|[+-]?INF|NaN)$`)

// init adds the whole-number datatypes to the kinds.
func init() {
	for n := range ranges {
		kinds[rdf.XSD+n] = number
	}
}

// datatypeOf is the datatype of a literal, also when it is implied.
func datatypeOf(t rdf.Term) string {
	switch {
	case t.Lang != "":
		return rdf.RDF + "langString"
	case t.Datatype == "":
		return rdf.XSD + "string"
	}
	return t.Datatype
}

// boolean reads a literal as true or false.
func boolean(t rdf.Term) (value, ok bool) {
	if t.Datatype != rdf.XSD+"boolean" {
		return false, false
	}
	return t.Value == "true" || t.Value == "1", forms["boolean"].MatchString(t.Value)
}

// wholeForm is the text of a whole number.
var wholeForm = regexp.MustCompile(`^[+-]?\d+$`)

// valid tells whether a literal's text fits its datatype. Datatypes that are not known are not checked.
func valid(t rdf.Term) bool {
	n, ok := strings.CutPrefix(t.Datatype, rdf.XSD)
	if !ok {
		return true
	}
	if limits, whole := ranges[n]; whole {
		v, ok := new(big.Int).SetString(strings.TrimPrefix(t.Value, "+"), 10)
		return ok && wholeForm.MatchString(t.Value) && inside(v, limits)
	}
	if re, ok := forms[n]; ok && !re.MatchString(t.Value) {
		return false
	}
	if n == "duration" {
		return !strings.HasSuffix(t.Value, "P") && !strings.HasSuffix(t.Value, "T")
	}
	if k := kinds[t.Datatype]; k == moment || k == day || k == clock {
		_, _, ok := timeOf(t.Value, k)
		return ok
	}
	return true
}

// inside tells whether a whole number is within the limits of its datatype.
func inside(v *big.Int, limits [2]string) bool {
	for i, l := range limits {
		if l == "" {
			continue
		}
		limit, _ := new(big.Int).SetString(l, 10)
		if c := v.Cmp(limit); i == 0 && c < 0 || i == 1 && c > 0 {
			return false
		}
	}
	return true
}

// layouts are the texts of dates and times, without their zone.
var layouts = map[kind]string{moment: "2006-01-02T15:04:05", day: "2006-01-02", clock: "15:04:05"}

// timeOf reads a date or time, and tells whether it has a zone.
func timeOf(v string, k kind) (at time.Time, zoned, ok bool) {
	next := k == moment && strings.Contains(v, "T24:00:00")
	if next {
		v = strings.Replace(v, "T24:00:00", "T00:00:00", 1)
	}
	if t, err := time.Parse(layouts[k], v); err == nil {
		return plusDay(t, next), false, true
	}
	t, err := time.Parse(layouts[k]+"Z07:00", v)
	return plusDay(t, next), true, err == nil
}

// plusDay moves a time that was written as 24:00 to the next day.
func plusDay(t time.Time, next bool) time.Time {
	if next {
		return t.AddDate(0, 0, 1)
	}
	return t
}

// compare orders two literals. They are not comparable when their datatypes do not go together, when the text of one
// does not fit, or when only one of two times has a zone.
func compare(a, b rdf.Term) (int, bool) {
	for _, t := range []rdf.Term{a, b} {
		if t.Kind != rdf.Literal || t.Lang != "" || !valid(t) {
			return 0, false
		}
	}
	ka, kb := kinds[a.Datatype], kinds[b.Datatype]
	if (ka == number || ka == float) && (kb == number || kb == float) {
		return compareNumbers(a, b, ka == float || kb == float)
	}
	if ka != kb {
		return 0, false
	}
	switch ka {
	case text:
		return strings.Compare(a.Value, b.Value), true
	case truth:
		x, _ := boolean(a)
		y, _ := boolean(b)
		return strings.Compare(strconv.FormatBool(x), strconv.FormatBool(y)), true
	case moment, day, clock:
		x, zx, _ := timeOf(a.Value, ka)
		y, zy, _ := timeOf(b.Value, kb)
		return x.Compare(y), zx == zy
	}
	return 0, false
}

// compareNumbers orders two numbers: exactly, or as floats when one of them is a float.
func compareNumbers(a, b rdf.Term, floats bool) (int, bool) {
	if !floats {
		x, okX := new(big.Rat).SetString(a.Value)
		y, okY := new(big.Rat).SetString(b.Value)
		if !okX || !okY {
			return 0, false
		}
		return x.Cmp(y), true
	}
	x, errX := strconv.ParseFloat(a.Value, 64)
	y, errY := strconv.ParseFloat(b.Value, 64)
	if errX != nil && math.Abs(x) != math.Inf(1) || errY != nil && math.Abs(y) != math.Inf(1) ||
		math.IsNaN(x) || math.IsNaN(y) {
		return 0, false
	}
	switch {
	case x < y:
		return -1, true
	case x > y:
		return 1, true
	}
	return 0, true
}
