// How a passage is cited in full, and how the numbers of a model's text are checked and put in order. Each passage says
// when it held, so that one that ended or was cancelled is not taken for the present.

package ask

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
)

// numbersRe finds the source numbers of a text, also several in one pair of brackets.
var numbersRe = regexp.MustCompile(`\[\d+(?:\s*,\s*\d+)*\]`)

// markRe finds the ways models write a source into a text, though it has a field of its own: [2], [2, 5], 【2】 and
// 【2†L1-L3】.
var markRe = regexp.MustCompile(`\s*(?:\[(\d+(?:\s*,\s*\d+)*)\]|【(\d+)[^】]*】)`)

// takeMarks takes the numbers of sources out of a text.
func takeMarks(text string) (string, []int) {
	var nums []int
	for _, m := range markRe.FindAllStringSubmatch(text, -1) {
		for x := range strings.SplitSeq(m[1]+m[2], ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(x))
			nums = append(nums, n)
		}
	}
	return strings.TrimSpace(markRe.ReplaceAllString(text, "")), nums
}

// when is the time the question is about, on both axes. Without one, passages of any time are looked at.
func (r *run) when() search.When {
	return search.When{ValidAt: r.vAt, ValidFrom: r.vFrom, ValidTo: r.vTo, TxAt: r.tx}
}

// passageOf cites a whole passage.
func passageOf(x map[string]any) Citation {
	title, text := loose.String(x["label"]), loose.String(x["text"])
	c := Citation{Kind: kindPassage, Role: "source", ID: loose.String(x["id"]), Text: orStr(title, "source"),
		EvidenceCount: 1,
		Evidence: []Quote{{Quote: strings.TrimSpace(text), DocID: loose.String(x["doc_id"]),
			DocTitle: loose.Text(title),
			Start:    intOf(x["start"]), End: intOf(x["end"]), Context: loose.Text(loose.String(x["table_header"]))}}}
	c.from, c.to = loose.String(x["valid_from"]), loose.String(x["valid_to"])
	return c
}

// passageRow is one numbered passage for the model writer. One that starts in the middle of a table has the header row
// of that table above it.
func passageRow(c Citation) string {
	held := "no date"
	if c.from != "" {
		held = "from " + nice(c.from) + " on"
	}
	if c.to != "" {
		held = fmt.Sprintf("held from %s until %s, not after", orStr(nice(c.from), "an unknown start"), nice(c.to))
	}
	name := c.Text
	if c.dated != "" {
		name += " (dated " + dayOf(c.dated).Format("Monday 2 January 2006") + ")"
	}
	text := c.Evidence[0].Quote
	if head := string(c.Evidence[0].Context); head != "" {
		text = head + "\n…\n" + text
	}
	return fmt.Sprintf("[%d] passage | %s | %s\n<<<\n%s\n>>>%s", c.N, name, held, text, spoken(c))
}

// spoken is a line with the days that words such as "last week" in a passage stand for, empty without any.
func spoken(c Citation) string {
	from := orStr(c.dated, c.from)
	var said []string
	for _, x := range knowledge.SpokenDays(c.Evidence[0].Quote, from) {
		a, b, long := strings.Cut(x.Days, " to ")
		days := niceDays(a)
		if long {
			days += " to " + niceDays(b)
		}
		said = append(said, fmt.Sprintf("“%s” is %s", x.Phrase, days))
	}
	if len(said) == 0 {
		return ""
	}
	return "\n    counted from " + nice(from) + ": " + strings.Join(said, ", ")
}

// niceDays writes a day or a month as people do, and leaves a year as it is.
func niceDays(d string) string {
	if month, err := time.Parse("2006-01", d); err == nil {
		return month.Format("January 2006")
	}
	return nice(d)
}

// quoted is the most characters of a passage that an answer shows as its quote.
const quoted = 600

// cited checks that a text cites sources and only ones that are there. It returns the text and the sources that go
// with it, numbered from 1 without a gap: those that the text cites, and every fact the rules answered from, which are
// the first ruled ones. A text that says what the sources do not speak of may cite none, and then nothing goes with it.
func (e *evidence) cited(text string, ruled int, absent bool) (string, []Citation, bool) {
	from := e.r.cites.list
	used, ok := map[int]bool{}, true
	each := func(change func(n int) int) string {
		return numbersRe.ReplaceAllStringFunc(text, func(m string) string {
			var out strings.Builder
			for x := range strings.SplitSeq(m[1:len(m)-1], ",") {
				n, _ := strconv.Atoi(strings.TrimSpace(x))
				fmt.Fprintf(&out, "[%d]", change(n))
			}
			return out.String()
		})
	}
	each(func(n int) int {
		used[n], ok = true, ok && n > 0 && n <= len(from)
		return n
	})
	if len(used) == 0 {
		return text, []Citation{}, absent && text != ""
	}
	if !ok {
		return "", nil, false
	}
	var kept []Citation
	now := map[int]int{}
	for _, c := range from {
		if !used[c.N] && (c.N > ruled || e.r.status == statusNone) {
			continue
		}
		now[c.N] = len(kept) + 1
		c.N, c.Evidence = now[c.N], slices.Clone(c.Evidence)
		if c.Kind == kindPassage {
			c.Evidence[0] = shorter(c.Evidence[0])
		}
		kept = append(kept, c)
	}
	return each(func(n int) int { return now[n] }), kept, true
}

// shorter cuts a quote to what an answer shows of it.
func shorter(q Quote) Quote {
	if rs := []rune(q.Quote); len(rs) > quoted {
		q.Quote, q.End = string(rs[:quoted])+"…", q.Start+quoted
	}
	return q
}
