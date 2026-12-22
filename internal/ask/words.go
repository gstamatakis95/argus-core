// Words: stemming and keys for matching names in a question, dates as the answer writes them, and one fact as a
// sentence (the helpers at the top of Python's ask.py).

package ask

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/search"
)

// Fact is a fact view as the search domain's explorer gives it.
type Fact = map[string]any

var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an the of to in on at by for from with about and or is are was were be been
being do does did has have had will would can could should it its this that these those there here what which who
whom whose when where why how many much any all some tell me show give list find us we you i our your their his her
they them as so if than then also please per vs not no yes get got know known knew believe believed think thought say
said did does into over under up down out off again ever still just only kind sort thing things something anything
record recorded graph knowledge base system data fact facts currently now today time during since before after until
between last next past previous ago same day week month quarter year change changed changes history happened happen
look looked like have having am s t`) {
		m[w] = true
	}
	return m
}()

var irregular = map[string]string{"used": "use", "using": "use", "uses": "use", "ran": "run", "paid": "pay",
	"pays": "pay", "people": "person", "has": "have", "had": "have", "owned": "own", "costs": "price", "cost": "price",
	"located": "locat", "location": "locat", "based": "locat", "employer": "work", "employed": "work",
	"subscription": "subscrib", "seats": "seat", "users": "seat", "licences": "seat", "licenses": "seat",
	"tier": "plan", "package": "plan"}

var (
	askWordRe = regexp.MustCompile(`[\p{L}\p{Nd}][\p{L}\p{M}\p{Nd}&.\-]*(?:'[a-z]+)?`)
	normRe    = regexp.MustCompile(`'s$|[.\-&]+$`)
	cmpRe     = regexp.MustCompile(`(?i)\b(more than|over|above|greater than|at least|less than|under|below|` +
		`fewer than|at most|exactly)\s+\$?(\d[\d,.]*)\s*(k|m)?\b`)
	numRe = regexp.MustCompile(`-?\d[\d,]*\.?\d*`)
)

// stem reduces a word to the stem names are matched on.
func stem(w string) string {
	w = strings.ToLower(w)
	if s, ok := irregular[w]; ok {
		return s
	}
	w = plural(w)
	if strings.HasSuffix(w, "ing") && len(w) > 5 {
		w = w[:len(w)-3]
	} else if strings.HasSuffix(w, "ed") && len(w) > 4 {
		w = w[:len(w)-2]
	}
	if strings.HasSuffix(w, "e") && len(w) > 4 {
		w = w[:len(w)-1]
	}
	if s, ok := irregular[w]; ok {
		return s
	}
	return w
}

// plural takes the plural ending off a word.
func plural(w string) string {
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") &&
		!strings.HasSuffix(w, "is") && len(w) > 3:
		return w[:len(w)-1]
	}
	return w
}

// norm is a folded word without a possessive or trailing punctuation.
func norm(w string) string {
	return normRe.ReplaceAllString(textutil.Fold(w), "")
}

// key is the words of a text as names are matched.
func key(text string) []string {
	ms := askWordRe.FindAllString(text, -1)
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = norm(m)
	}
	return out
}

// keyStr joins a key into one map key.
func keyStr(k []string) string {
	return strings.Join(k, "\x00")
}

// nice writes a date as 1 Mar 2026; what is not a date stays as it is.
func nice(d string) string {
	if d == "" {
		return ""
	}
	if len(d) < 10 {
		return d
	}
	x, err := time.Parse("2006-01-02", d[:10])
	if err != nil {
		return d
	}
	return fmtDay(x)
}

// moment writes an instant as a day when it is the last minute of one, else as 1 Mar 2026 09:00 UTC.
func moment(t string) string {
	if t == "" {
		return ""
	}
	x, err := parseInstant(t)
	if err != nil {
		return nice(t)
	}
	if x.Hour() == 23 && x.Minute() == 59 {
		return nice(t)
	}
	return fmt.Sprintf("%s %02d:%02d UTC", nice(t), x.Hour(), x.Minute())
}

// parseInstant reads an ISO instant or day.
func parseInstant(t string) (time.Time, error) {
	t = strings.Replace(t, "Z", "+00:00", 1)
	for _, l := range []string{"2006-01-02T15:04:05.999999999-07:00", "2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04-07:00", "2006-01-02"} {
		if x, err := time.Parse(l, t); err == nil {
			return x, nil
		}
	}
	return time.Time{}, fmt.Errorf("not a time: %q", t)
}

// period is a fact's valid interval in words.
func period(f Fact) string {
	a, b := s(f["valid_from"]), s(f["valid_to"])
	switch {
	case a != "" && b != "":
		return "from " + nice(a) + " until " + nice(b)
	case a != "":
		return "since " + nice(a)
	case b != "":
		return "until " + nice(b)
	}
	return ""
}

// periodTail is ", <period>" when the fact has one.
func periodTail(f Fact) string {
	if p := period(f); p != "" {
		return ", " + p
	}
	return ""
}

// s reads a string.
func s(v any) string {
	x, _ := v.(string)
	return x
}

// m reads a map.
func m(v any) map[string]any {
	x, _ := v.(map[string]any)
	return x
}

// subj, obj and prop are the ends and the property of a fact view.
func subj(f Fact) map[string]any { return m(f["subject"]) }

// obj is the object entity of a fact view, or nil.
func obj(f Fact) map[string]any { return m(f["object"]) }

// prop is the property of a fact view.
func prop(f Fact) map[string]any { return m(f["property"]) }

// value is the object's name or the value of a fact, as text.
func value(f Fact) string {
	if o := obj(f); o != nil {
		return s(o["name"])
	}
	if f["value"] != nil {
		return search.PyStr(f["value"])
	}
	return search.PyStr(f["value_norm"])
}

// num reads the first number in a text.
func num(v string) (float64, bool) {
	x := numRe.FindString(v)
	if x == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(x, ",", ""), 64)
	return f, err == nil
}

// verb splits a property label that reads as a verb in the third person ("subscribes to") into its base and the
// rest ("subscribe", "to").
func verb(label string) (string, string, bool) {
	first, rest, _ := strings.Cut(label, " ")
	if strings.HasSuffix(first, "s") && !strings.HasSuffix(first, "ss") && len(first) > 3 && first != "status" &&
		first != "address" && first != "business" {
		if strings.HasSuffix(first, "ies") {
			return first[:len(first)-3] + "y", rest, true
		}
		return first[:len(first)-1], rest, true
	}
	return "", "", false
}

// stance is a fact's assertion status, asserted when unset.
func stance(f Fact) string {
	if st := s(f["assertion_status"]); st != "" {
		return st
	}
	return "asserted"
}

// Sentence is one fact as a sentence, with its subject and value in bold.
func Sentence(f Fact, past bool) string {
	sb := "Something"
	if e := subj(f); e != nil {
		sb = s(e["name"])
	}
	p, v := s(prop(f)["label"]), value(f)
	is, does := "is", "does"
	if past {
		is, does = "was", "did"
	}
	var core, neg string
	if prop(f)["kind"] == "data" {
		core = fmt.Sprintf("**%s**'s %s %s **%s**", sb, p, is, v)
		neg = fmt.Sprintf("**%s**'s %s %s not **%s**", sb, p, is, v)
	} else {
		core = fmt.Sprintf("**%s** %s **%s**", sb, p, v)
		if base, rest, ok := verb(p); ok {
			neg = strings.ReplaceAll(fmt.Sprintf("**%s** %s not %s %s **%s**", sb, does, base, rest, v), "  ", " ")
		} else {
			neg = fmt.Sprintf("It is not the case that **%s** %s **%s**", sb, p, v)
		}
	}
	switch st := stance(f); st {
	case "negated":
		return neg
	case "asserted":
		return core
	default:
		return fmt.Sprintf("%s (%s, not stated as fact)", core, st)
	}
}

// factWords are the stems of a fact's subject, property and value.
func factWords(f Fact) map[string]bool {
	name := ""
	if e := subj(f); e != nil {
		name = s(e["name"])
	}
	out := map[string]bool{}
	for _, t := range key(name + " " + s(prop(f)["label"]) + " " + value(f)) {
		out[stem(t)] = true
	}
	return out
}
