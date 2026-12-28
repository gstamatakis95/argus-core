// Literal detection and type normalisation: dates to ISO 8601, money to an amount with an ISO 4217 code, numbers to
// their canonical form, anything else to a trimmed, lower-cased string.

package knowledge

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"

	"github.com/dlclark/regexp2"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

var months = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september",
	"october", "november", "december"}

const monAlt = "January|February|March|April|May|June|July|August|September|October|November|December"

var (
	dateCore  = `(?:(\d{4})-(\d{2})-(\d{2})|(` + monAlt + `) (\d{1,2}), (\d{4})|(\d{1,2}) (` + monAlt + `) (\d{4}))`
	dateRx    = regexp.MustCompile(`\b` + dateCore + `\b`)
	dateFull  = regexp.MustCompile(`^` + dateCore + `$`)
	moneyCore = `(?:\$\s?([\d,]+(?:\.\d+)?)(k)?|\b(USD|EUR|GBP) ([\d,]+(?:\.\d+)?)|\b([\d,]+(?:\.\d+)?) ` +
		`(dollars|euros|pounds))`
	moneyRx    = regexp.MustCompile(moneyCore)
	moneyFull  = regexp.MustCompile(`^` + moneyCore + `$`)
	moneyAfter = regexp.MustCompile(`^([\d,]+(?:\.\d+)?) (USD|EUR|GBP)$`)
	intRx      = regexp2.MustCompile(`(?<![\w.$-])\d[\d,]*(?:\.\d+)?(?![\w-])`, regexp2.None)
	emailCore  = `\[EMAIL_[0-9a-f]{8}\]|\b[\w.+-]+@[\w-]+(?:\.[\w-]+)+\b`
	emailRx    = regexp.MustCompile(emailCore)
	emailFull  = regexp.MustCompile(`^(?:` + emailCore + `)$`)
	intFull    = regexp.MustCompile(`^-?\d[\d,]*$`)
	numFull    = regexp.MustCompile(`^-?\d[\d,]*\.\d+$`)
	currency   = map[string]string{"dollars": "USD", "euros": "EUR", "pounds": "GBP"}
)

// Literal is one value found in a text: where, its datatype and its normalised form.
type Literal struct {
	Start, End int
	Datatype   string
	Norm       string
}

// FindValues returns the non-overlapping literals of a text, longest patterns first, in text order.
func FindValues(text string) []Literal {
	var out []Literal
	add := func(s, e int, dtype, norm string) {
		for _, l := range out {
			if s < l.End && l.Start < e {
				return
			}
		}
		out = append(out, Literal{s, e, dtype, norm})
	}
	for _, m := range emailRx.FindAllStringIndex(text, -1) {
		add(m[0], m[1], "string", text[m[0]:m[1]])
	}
	for _, m := range dateRx.FindAllStringIndex(text, -1) {
		_, n := Normalize(text[m[0]:m[1]], "date")
		add(m[0], m[1], "date", n)
	}
	for _, m := range moneyRx.FindAllStringIndex(text, -1) {
		_, n := Normalize(text[m[0]:m[1]], "money")
		add(m[0], m[1], "money", n)
	}
	runes := []rune(text)
	for m, _ := intRx.FindStringMatch(text); m != nil; m, _ = intRx.FindNextMatch(m) {
		s := len(string(runes[:m.Index]))
		g := m.String()
		dtype := "integer"
		if strings.Contains(g, ".") {
			dtype = "number"
		}
		add(s, s+len(g), dtype, strings.ReplaceAll(g, ",", ""))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].End < out[j].End
	})
	return out
}

// Normalize returns the datatype and canonical string of a raw value, datatype empty means detect it.
func Normalize(raw any, datatype string) (string, string) {
	s := strings.TrimSpace(loose.Show(raw))
	if dt, n, ok := normTyped(s, datatype); ok {
		return dt, n
	}
	low := strings.ToLower(s)
	if datatype == "boolean" && (low == "true" || low == "false" || low == "yes" || low == "no") {
		return "boolean", strconv.FormatBool(low == "true" || low == "yes")
	}
	if emailFull.MatchString(s) {
		return "string", s
	}
	if datatype == "enum" {
		return "enum", strings.Join(strings.Fields(low), " ")
	}
	return "string", strings.Join(strings.Fields(low), " ")
}

// normalized is Normalize for a value of a property. One whose range is a string is read as what it looks like.
func normalized(p Property, raw any) (string, string) {
	if p.Range == "string" {
		return Normalize(raw, "")
	}
	return Normalize(raw, p.Range)
}

// normTyped reads a date, an amount of money or a number, as the datatype allows (any when empty).
func normTyped(s, datatype string) (string, string, bool) {
	if datatype == "" || datatype == "date" {
		if d, ok := normDate(s); ok {
			return "date", d, true
		}
	}
	if datatype == "" || datatype == "money" {
		if m, ok := normMoney(s); ok {
			return "money", m, true
		}
	}
	if datatype == "" || datatype == "integer" || datatype == "number" {
		return normNumber(s)
	}
	return "", "", false
}

// normNumber reads a whole integer or decimal number, commas allowed.
func normNumber(s string) (string, string, bool) {
	if intFull.MatchString(s) {
		n, _ := new(big.Int).SetString(strings.ReplaceAll(s, ",", ""), 10)
		return "integer", n.String(), true
	}
	if numFull.MatchString(s) {
		f, _ := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
		return "number", formatNumber(f), true
	}
	return "", "", false
}

// normDate reads a whole date in one of the three shapes.
func normDate(s string) (string, bool) {
	m := dateFull.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	if m[1] != "" {
		return m[1] + "-" + m[2] + "-" + m[3], true
	}
	mon, day, year := m[4], m[5], m[6]
	if mon == "" {
		mon, day, year = m[8], m[7], m[9]
	}
	d, _ := strconv.Atoi(day)
	return fmt.Sprintf("%s-%02d-%02d", year, monthIndex(mon), d), true
}

// monthIndex is the number of a month name.
func monthIndex(name string) int {
	for i, m := range months {
		if m == strings.ToLower(name) {
			return i + 1
		}
	}
	return 0
}

// normMoney reads a whole amount of money.
func normMoney(s string) (string, bool) {
	if m := moneyFull.FindStringSubmatch(s); m != nil {
		var amt float64
		cur := "USD"
		switch {
		case m[1] != "":
			amt = parseAmount(m[1])
			if m[2] != "" {
				amt *= 1000
			}
		case m[3] != "":
			amt, cur = parseAmount(m[4]), m[3]
		default:
			amt, cur = parseAmount(m[5]), currency[m[6]]
		}
		return strconv.FormatFloat(amt, 'f', 2, 64) + " " + cur, true
	}
	if m := moneyAfter.FindStringSubmatch(s); m != nil {
		return strconv.FormatFloat(parseAmount(m[1]), 'f', 2, 64) + " " + m[2], true
	}
	return "", false
}

// parseAmount reads a number with thousands separators.
func parseAmount(s string) float64 {
	f, _ := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	return f
}

// formatNumber writes a number with at least one decimal, in the form that stored values have.
func formatNumber(f float64) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return map[bool]string{true: "inf", false: "nan"}[math.IsInf(f, 1)]
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, expS, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expS)
	if exp < -4 || exp >= 16 {
		sign := "+"
		if exp < 0 {
			sign, exp = "-", -exp
		}
		return fmt.Sprintf("%se%s%02d", mant, sign, exp)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Compatible tells whether a detected literal type satisfies a declared property datatype.
func Compatible(datatype, found string) bool {
	if datatype == found {
		return true
	}
	switch [2]string{datatype, found} {
	case [2]string{"number", "integer"}, [2]string{"string", "enum"}, [2]string{"enum", "string"},
		[2]string{"string", "integer"}, [2]string{"string", "number"}:
		return true
	}
	return false
}

// TolerantEqual matches values loosely: numbers within 1%, strings with token F1 of at least 0.8.
func TolerantEqual(a, b, datatype string) bool {
	if a == b {
		return true
	}
	switch datatype {
	case "integer", "number", "money":
		fa, fb := strings.Fields(a), strings.Fields(b)
		if len(fa) == 0 || len(fb) == 0 {
			return false
		}
		x, err1 := strconv.ParseFloat(fa[0], 64)
		y, err2 := strconv.ParseFloat(fb[0], 64)
		if err1 != nil || err2 != nil {
			return false
		}
		return strings.Join(fa[1:], " ") == strings.Join(fb[1:], " ") &&
			math.Abs(x-y) <= 0.01*math.Max(math.Abs(x), math.Abs(y))
	case "string", "enum":
		return textutil.TokenF1(a, b) >= 0.8
	}
	return false
}
