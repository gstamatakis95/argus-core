// The checks that need no model, and how the checks of a question add up to its verdict.

package answertests

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	pb "github.com/gstamatakis95/argus-core/gen/go/argus/answertests/v1"
)

// The names of the checks, and the status of an answer that says it has none.
const (
	checkAnswer    = "answer"
	checkStatement = "statement"
	checkFact      = "fact"
	checkUnknown   = "unknown"
	checkSparql    = "sparql"
	statusNone     = "none"
)

// asks says whether a question is put to Ask: one that has only a query is not.
func asks(c *pb.Checks) bool {
	return c.GetUnknown() || c.GetAnswer() != "" || len(c.GetStatements()) > 0 || len(c.GetFacts()) > 0
}

// rank orders the verdicts from good to bad, -1 for what is none.
func rank(v pb.Verdict) int {
	return slices.Index([]pb.Verdict{pb.Verdict_VERDICT_RIGHT, pb.Verdict_VERDICT_PARTLY, pb.Verdict_VERDICT_WRONG}, v)
}

// overall is the worst verdict of the checks. A question is only right when every check was graded.
func overall(checks []*pb.CheckResult) pb.Verdict {
	worst, open := 0, len(checks) == 0
	for _, c := range checks {
		worst, open = max(worst, rank(c.Verdict)), open || rank(c.Verdict) < 0
	}
	if worst == 0 && open {
		return pb.Verdict_VERDICT_NOT_GRADED
	}
	return pb.Verdict_VERDICT_RIGHT + pb.Verdict(worst)
}

// passed is right or wrong.
func passed(ok bool) pb.Verdict {
	if ok {
		return pb.Verdict_VERDICT_RIGHT
	}
	return pb.Verdict_VERDICT_WRONG
}

// plainChecks runs the checks that read the answer without a model.
func plainChecks(c *pb.Checks, a *pb.Answer) []*pb.CheckResult {
	var out []*pb.CheckResult
	if c.Unknown {
		ok := a.Status == statusNone
		why := "argus gave an answer"
		if ok {
			why = "argus said it does not know"
		}
		out = append(out, &pb.CheckResult{Check: checkUnknown, Expected: "argus does not know", Verdict: passed(ok),
			Reason: why})
	}
	for _, f := range c.Facts {
		at := slices.IndexFunc(a.Citations, func(x *pb.Citation) bool { return cites(x, f) })
		why := "the answer does not cite it"
		if at >= 0 {
			why = "the answer cites it"
		}
		out = append(out, &pb.CheckResult{Check: checkFact, Expected: factText(f), Verdict: passed(at >= 0),
			Reason: why})
	}
	return out
}

// wordChecks gives one verdict to every check that needs a model.
func wordChecks(c *pb.Checks, v pb.Verdict, why string) []*pb.CheckResult {
	var out []*pb.CheckResult
	if c.Answer != "" {
		out = append(out, &pb.CheckResult{Check: checkAnswer, Expected: c.Answer, Verdict: v, Reason: why})
	}
	for _, x := range c.Statements {
		out = append(out, &pb.CheckResult{Check: checkStatement, Expected: x, Verdict: v, Reason: why})
	}
	return out
}

// factText writes an expected fact, with "any" for what it leaves open.
func factText(f *pb.Fact) string {
	parts := []string{f.Subject, f.Property, f.Value}
	for i, p := range parts {
		if p == "" {
			parts[i] = "any"
		}
	}
	return strings.Join(parts, " | ")
}

// cites says whether a citation is an expected fact.
func cites(c *pb.Citation, f *pb.Fact) bool {
	property := f.Property == "" || plain(f.Property) == plain(c.Property) || plain(f.Property) == plain(c.PropertyId)
	return c.Kind == checkFact && !c.Denied && property && sameValue(f.Value, c.Value) &&
		(f.Subject == "" || plain(f.Subject) == plain(c.Subject))
}

// thousands finds a comma that only groups the digits of a number.
var thousands = regexp.MustCompile(`(\d),(\d{3})\b`)

// sameValue compares two values. In one with a digit every sign counts, since it may tell a range, a date or a currency
// from another, so only case, spacing and the commas of thousands may differ.
func sameValue(a, b string) bool {
	if !strings.ContainsFunc(a+b, unicode.IsDigit) {
		return plain(a) == plain(b)
	}
	tidy := func(s string) string {
		return thousands.ReplaceAllString(strings.ToLower(strings.Join(strings.Fields(s), " ")), "$1$2")
	}
	return tidy(a) == tidy(b)
}

// plain reduces a name to its letters and digits in lower case, so that writing it a little differently does not
// matter. A plus or a hash after a letter stays, as in C++ and C#.
func plain(s string) string {
	var b strings.Builder
	last := ' '
	for _, r := range strings.ToLower(s) {
		sign := (r == '+' || r == '#') && (unicode.IsLetter(last) || last == r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) || sign {
			b.WriteRune(r)
		}
		last = r
	}
	return b.String()
}

// sparql runs the query of a question and compares its rows. The rows that came back are not kept, because nothing
// says which sources they rest on when one is deleted later.
func (s *Service) sparql(ctx context.Context, run *pb.Run, q *pb.Question) (*pb.CheckResult, error) {
	want := spaced(q.Checks.Sparql.Rows)
	out := &pb.CheckResult{Check: checkSparql, Expected: strings.Join(want, "\n")}
	got, err := s.Querier.Rows(ctx, q.Checks.Sparql.Query, q.AsOf, knownAt(run))
	if errors.Is(err, ErrInvalid) {
		out.Verdict, out.Reason = pb.Verdict_VERDICT_NOT_GRADED, "the query cannot be run: "+err.Error()
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	got = spaced(got)
	hit := 0
	for _, w := range want {
		if slices.Contains(got, w) {
			hit++
		}
	}
	out.Verdict = passed(hit == len(want) && len(got) == len(want))
	out.Reason = fmt.Sprintf("%d of %d expected rows came back, and %d others", hit, len(want), len(got)-hit)
	return out, nil
}

// spaced is rows with the values of each joined by " | ", however a person spaced them, sorted and without doubles.
func spaced(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		cells := strings.Split(r, "|")
		for j, c := range cells {
			cells[j] = strings.TrimSpace(c)
		}
		out[i] = strings.Join(cells, " | ")
	}
	slices.Sort(out)
	return slices.Compact(out)
}
