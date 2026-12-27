// Package xsd reads the texts of the XML Schema datatypes that the rules and the shapes compare by value: numbers,
// booleans, dates and times.
package xsd

import (
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Integers gives the lowest and highest value of the whole-number datatypes. Empty means no limit.
var Integers = map[string][2]string{"integer": {}, "long": {"-9223372036854775808", "9223372036854775807"},
	"int": {"-2147483648", "2147483647"}, "short": {"-32768", "32767"}, "byte": {"-128", "127"},
	"nonNegativeInteger": {"0", ""}, "positiveInteger": {"1", ""}, "nonPositiveInteger": {"", "0"},
	"negativeInteger": {"", "-1"}, "unsignedLong": {"0", "18446744073709551615"}, "unsignedInt": {"0", "4294967295"},
	"unsignedShort": {"0", "65535"}, "unsignedByte": {"0", "255"}}

// The texts of the numbers.
var (
	WholeForm   = regexp.MustCompile(`^[+-]?\d+$`)
	DecimalForm = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)$`)
	FloatForm   = regexp.MustCompile(`^([+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?|[+-]?INF|NaN)$`)
)

// Language is the pattern of a language tag.
var Language = regexp.MustCompile(`^[a-zA-Z]{1,8}(-[a-zA-Z0-9]{1,8})*$`)

// Zone is the pattern of the optional time zone at the end of a date.
const Zone = `(Z|[+-](?:(?:0\d|1[0-3]):[0-5]\d|14:00))?$`

// The patterns of the parts of a date and of a time.
const (
	dayPart   = `(-?(?:[1-9]\d{3,}|0\d{3}))-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])`
	clockPart = `((?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d|24:00:00)(\.\d+)?`
)

// The texts of dates and times. Their groups are the year, the month, the day, the time, the fraction of the second and
// the zone, as far as the datatype has them.
var (
	momentForm = regexp.MustCompile(`^` + dayPart + `T` + clockPart + Zone)
	dayForm    = regexp.MustCompile(`^` + dayPart + `()()` + Zone)
	clockForm  = regexp.MustCompile(`^()()()((?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d)(\.\d+)?` + Zone)
)

// timeForms are the texts of the datatypes that Time reads.
var timeForms = map[string]*regexp.Regexp{"dateTime": momentForm, "dateTimeStamp": momentForm, "date": dayForm,
	"time": clockForm}

// The calendar repeats itself after a cycle of 400 years.
const (
	cycleYears   = 400
	cycleSeconds = 146_097 * 86_400
)

// Time reads a dateTime, dateTimeStamp, date or time as seconds on one scale, and tells whether it has a zone. Years
// may be negative and may have more than four digits.
func Time(datatype, text string) (at *big.Rat, zoned, ok bool) {
	form := timeForms[datatype]
	if form == nil {
		return nil, false, false
	}
	m := form.FindStringSubmatch(text)
	if m == nil || strings.HasPrefix(m[4], "24") && strings.Trim(m[5], ".0") != "" {
		return nil, false, false
	}
	seconds, ok := daySeconds(m[1], m[2], m[3])
	if !ok {
		return nil, false, false
	}
	seconds.Add(seconds, big.NewInt(clockSeconds(m[4])-zoneSeconds(m[6])))
	at = new(big.Rat).SetInt(seconds)
	if m[5] != "" {
		fraction, _ := new(big.Rat).SetString("0" + m[5])
		at.Add(at, fraction)
	}
	return at, m[6] != "", true
}

// daySeconds is where a day starts, false when its month has no such day. Without a year it is the start of the scale.
func daySeconds(year, month, day string) (*big.Int, bool) {
	if year == "" {
		return new(big.Int), true
	}
	y, _ := new(big.Int).SetString(year, 10)
	inCycle := new(big.Int)
	cycles, _ := new(big.Int).DivMod(y, big.NewInt(cycleYears), inCycle)
	mo, _ := strconv.Atoi(month)
	d, _ := strconv.Atoi(day)
	t := time.Date(cycleYears+int(inCycle.Int64()), time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	cycles.Mul(cycles, big.NewInt(cycleSeconds))
	return cycles.Add(cycles, big.NewInt(t.Unix())), t.Day() == d
}

// clockSeconds is a time of day as seconds, 0 when it is empty.
func clockSeconds(clock string) int64 {
	var out int64
	for part := range strings.SplitSeq(clock, ":") {
		n, _ := strconv.ParseInt(part, 10, 64)
		out = out*60 + n
	}
	return out
}

// zoneSeconds is how far a zone is ahead of UTC.
func zoneSeconds(zone string) int64 {
	if zone == "" || zone == "Z" {
		return 0
	}
	ahead := clockSeconds(zone[1:] + ":00")
	if zone[0] == '-' {
		return -ahead
	}
	return ahead
}

// Value writes the value of a text in a way that is the same for every text of the same value: "1" and "01", or the
// same moment in two zones. Whole numbers and decimals share their values, floats and doubles have their own. It is
// false for a datatype that is not compared by value and for a text that does not fit its datatype.
func Value(datatype, text string) (string, bool) {
	_, whole := Integers[datatype]
	switch {
	case whole && WholeForm.MatchString(text), datatype == "decimal" && DecimalForm.MatchString(text):
		n, ok := new(big.Rat).SetString(text)
		if !ok {
			return "", false
		}
		return "number " + n.RatString(), true
	case datatype == "float" && FloatForm.MatchString(text):
		return "float " + floatValue(text, 32), true
	case datatype == "double" && FloatForm.MatchString(text):
		return "double " + floatValue(text, 64), true
	case datatype == "boolean":
		value, ok := map[string]string{"true": "true", "1": "true", "false": "false", "0": "false"}[text]
		return "boolean " + value, ok
	}
	at, zoned, ok := Time(datatype, text)
	if !ok {
		return "", false
	}
	if datatype == "dateTimeStamp" {
		datatype = "dateTime"
	}
	return datatype + " " + at.RatString() + " " + strconv.FormatBool(zoned), true
}

// floatValue writes a float of 32 or 64 bits. A number that is too large is infinite, and both zeros are one.
func floatValue(text string, bits int) string {
	f, _ := strconv.ParseFloat(text, bits)
	if f == 0 {
		return "0"
	}
	return strconv.FormatFloat(f, 'g', -1, bits)
}
