// The clusters suite: do texts that belong together end up in one group? It makes two invented piles of texts whose
// right groups are known. The first are error reports of 24 kinds, where every second kind is the near twin of another
// one, and each report has its own times, ids, hosts and names. The second are notes on eight subjects that share no
// wording. A third pile has many kinds of error, and is taken in once in one go and once in parts, as documents come in
// over the days. No model is called, so the topics come from the words alone.

package evals

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
)

const (
	clusterReports = 1200
	clusterNotes   = 400
	clusterSeeds   = 3

	manyKinds    = 200
	manyReports  = 8000
	manyParts    = 20
	manyDistance = 0.4 // the standard of the Clusters screen
)

// clusterGates are what the groups must meet. The scores are B-cubed F1 against the right groups.
var clusterGates = []kgate{
	{"Reports of one error are together", "patterns_kinds", ">=", "0.95", true},
	{"Near twins are told apart", "patterns_twins", ">=", "0.80", false},
	{"Many kinds of error are told apart", "patterns_many", ">=", "0.95", true},
	{"Taken in part by part, the groups are the same", "patterns_parts", ">=", "0.98", true},
	{"Notes on one subject are together, from words alone", "topics", ">=", "0.80", true},
	{"The suggested number of topics is close", "topics_off", "<=", "2", false},
}

// RunClusters groups both piles, each made from several seeds, and scores the mean.
func RunClusters(_ context.Context, env *pipeline.Env) (M, error) {
	how, err := grouping.Patterns.Build(struct{}{}, env.Algorithms[grouping.Patterns.Name()], nil)
	if err != nil {
		return nil, err
	}
	by, err := grouping.Topics.Build(struct{}{}, env.Algorithms[grouping.Topics.Name()], nil)
	if err != nil {
		return nil, err
	}
	sums, m := map[string]float64{}, M{}
	add := func(key string, v float64) {
		sums[key] += v / clusterSeeds
		m[key] = sums[key]
	}
	for seed := range uint64(clusterSeeds) {
		g := &pile{r: rand.New(rand.NewPCG(seed, 7))} //nolint:gosec // it must repeat, not be secret
		g.reports()
		f := together(how, g.texts)
		twins, wordings := make([]int, len(g.of)), len(f.Leaves)
		for i, k := range g.of {
			twins[i] = k / 2
		}
		add("wordings", float64(wordings))
		add("patterns_kinds", agreement(cutTo(f, 12), twins))
		add("patterns_twins", agreement(cutTo(f, 24), g.of))
		add("patterns_standard", agreement(textsOf(f, f.Cut(0.5)), g.of))

		n := &pile{r: g.r}
		n.notes()
		f = together(how, n.texts)
		p := grouping.Points{}
		words := make([][]int32, len(f.Leaves))
		for i, l := range f.Leaves {
			words[i], p.Texts = l.Words, append(p.Texts, l.Texts)
		}
		p.Vectors, p.Dims = grouping.WordVectors(words, p.Texts, f.Words)
		centres := by.Centres(p, len(noteSubjects))
		of := make([]int, len(f.Of))
		for i, l := range f.Of {
			of[i], _ = grouping.Closest(p.Vectors[l], centres)
		}
		add("topics", agreement(of, n.of))
		add("topics_off", math.Abs(float64(grouping.Suggest(p, by)-len(noteSubjects))))
	}
	g := &pile{r: rand.New(rand.NewPCG(1, 7))} //nolint:gosec // it must repeat, not be secret
	g.many()
	f := together(how, g.texts)
	whole, parts := textsOf(f, f.Cut(manyDistance)), inParts(how, g.texts)
	m["patterns_many"], m["patterns_parts"] = agreement(whole, g.of), agreement(parts, whole)
	return gated(m, clusterGates), nil
}

// inParts takes in texts a part at a time and looks at the groups after each. It returns the last groups.
func inParts(how grouping.Patterner, texts []string) []int {
	c := how.Open()
	var f *grouping.Forest
	for part := range slices.Chunk(texts, len(texts)/manyParts) {
		for _, s := range part {
			c.Weigh(c.Add(how.Wording(s)), 1)
		}
		f = c.Forest()
	}
	return textsOf(f, f.Cut(manyDistance))
}

// together takes in texts one after the other, each with a wording of its own.
func together(how grouping.Patterner, texts []string) *grouping.Forest {
	c := how.Open()
	for _, s := range texts {
		c.Weigh(c.Add(how.Wording(s)), 1)
	}
	return c.Forest()
}

// cutTo cuts a forest at the distance that leaves a number of groups.
func cutTo(f *grouping.Forest, groups int) []int {
	d := 0.0
	for ; d < 1 && len(f.Cut(d)) > groups; d += 0.01 {
	}
	return textsOf(f, f.Cut(d))
}

// textsOf is the group of each text.
func textsOf(f *grouping.Forest, gs []grouping.Group) []int {
	in := make([]int, len(f.Leaves))
	for g := range gs {
		for _, l := range gs[g].Leaves {
			in[l] = g
		}
	}
	of := make([]int, len(f.Of))
	for t, l := range f.Of {
		of[t] = in[l]
	}
	return of
}

// agreement is the B-cubed F1 of groups against the right ones.
func agreement(got, want []int) float64 {
	p, g, order := map[string]string{}, map[string]string{}, make([]string, len(got))
	for i := range got {
		k := fmt.Sprint(i)
		order[i], p[k], g[k] = k, fmt.Sprint(got[i]), fmt.Sprint(want[i])
	}
	f1, _ := num(metrics.BCubed(p, g, order)["f1"])
	return f1
}

// pile is a pile of invented texts, each with the number of its right group.
type pile struct {
	r     *rand.Rand
	texts []string
	of    []int
}

// one picks one of some words.
func (p *pile) one(words ...string) string { return words[p.r.IntN(len(words))] }

// hex makes a code.
func (p *pile) hex(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = "0123456789abcdef"[p.r.IntN(16)]
	}
	return string(b)
}

// report is one kind of error report.
type report struct {
	kind, says string
	frames     []string
}

var (
	reportParts = strings.Fields("auth billing ledger search upload report session catalog export profile")
	reportRoles = strings.Fields("Controller Service Repository Client Handler Validator Mapper Cache")
	reportVerbs = strings.Fields("load save check parse send open resolve apply decode refresh")
	reportKinds = strings.Fields("NullPointerException AccessDeniedException SocketTimeoutException SQLException " +
		"IllegalStateException TokenExpiredException")
	reportSays = []string{"cannot read field for user %U", "request %H denied for user %U from %I",
		"no answer from host %S after %N ms", "deadlock on row %N of table %S", "token %H expired at %T",
		"object %H not found in bucket %S"}
	reportEnd = []string{"org.web.Filter.doFilter", "org.web.Chain.next", "org.web.Dispatcher.dispatch",
		"org.server.Http.process", "org.server.Pool.run", "java.lang.Thread.run"}
)

// reports fills the pile with error reports. A few kinds make up most of them, as in real life.
func (p *pile) reports() {
	var kinds []report
	for i := range 12 {
		a := report{kind: reportKinds[i%6], says: reportSays[p.r.IntN(6)]}
		a.frames = p.frames()
		b := a
		b.frames = slices.Clone(a.frames)
		if i%2 == 0 {
			b.kind = reportKinds[(i+3)%6]
		} else {
			b.frames[0] = "com.shop.pay." + p.one(reportRoles...) + "." + p.one(reportVerbs...)
			b.frames[1] = "com.shop.pay.Gate" + p.one(reportRoles...) + "." + p.one(reportVerbs...)
		}
		kinds = append(kinds, a, b)
	}
	for range clusterReports {
		k := int(float64(len(kinds)) * math.Pow(p.r.Float64(), 1.6))
		p.of, p.texts = append(p.of, k), append(p.texts, p.report(kinds[k]))
	}
}

// many fills the pile with reports of many kinds. The frames of a kind are drawn from the same few thousand.
func (p *pile) many() {
	kinds := make([]report, manyKinds)
	for i := range kinds {
		kinds[i] = report{kind: reportKinds[i%6], says: reportSays[p.r.IntN(6)], frames: p.frames()}
	}
	for range manyReports {
		k := int(float64(manyKinds) * math.Pow(p.r.Float64(), 1.6))
		p.of, p.texts = append(p.of, k), append(p.texts, p.report(kinds[k]))
	}
}

// frames are the lines of the program that failed.
func (p *pile) frames() []string {
	var out []string
	for range 8 {
		out = append(out, "com.shop."+p.one(reportParts...)+"."+p.one("Core", "Remote", "Local")+
			p.one(reportRoles...)+"."+p.one(reportVerbs...))
	}
	return out
}

// report writes one report of a kind.
func (p *pile) report(k report) string {
	says := strings.NewReplacer("%H", p.hex(12), "%N", fmt.Sprint(p.r.IntN(90000)),
		"%U", p.one("alice", "bob", "carol", "dimitra", "erik", "fatima", "hana", "ivan", "june", "kofi"),
		"%I", fmt.Sprintf("10.%d.%d.%d", p.r.IntN(255), p.r.IntN(255), p.r.IntN(255)),
		"%S", p.one("orders", "customers", "invoices", "archive", "media", "events"),
		"%T", p.time("T")+"Z").Replace(k.says)
	var b strings.Builder
	fmt.Fprintf(&b, "%s ERROR host=%s-%s trace=%s\n%s: %s\n", p.time(" "), p.one("web", "api", "worker"), p.hex(5),
		p.hex(32), k.kind, says)
	for i, f := range k.frames {
		if i == 4 && p.r.IntN(4) == 0 {
			b.WriteString("  at com.shop.util.Retry.again(Retry.java:12)\n")
		}
		fmt.Fprintf(&b, "  at %s(%s.java:%d)\n", f, strings.Split(f, ".")[3], 10+p.r.IntN(400))
	}
	for _, f := range reportEnd {
		fmt.Fprintf(&b, "  at %s(Web.java:%d)\n", f, 10+p.r.IntN(400))
	}
	return b.String()
}

// time is some time of a month.
func (p *pile) time(between string) string {
	return fmt.Sprintf("2026-12-%02d%s%02d:%02d:%02d", 1+p.r.IntN(28), between, p.r.IntN(24), p.r.IntN(60),
		p.r.IntN(60))
}

// noteSubjects are the words people use for each subject.
var noteSubjects = []string{
	"login password token session account locked denied sign credentials expired reset identity permission role",
	"backup restore snapshot storage bucket quota disk archive retention copy volume tape recovery replica",
	"invoice payment refund charge card currency billing discount receipt subscription tax overdue price credit",
	"latency timeout slow queue throughput cache load memory processor spike traffic saturation capacity thread",
	"certificate encryption key cipher handshake secret rotation vault signature trust chain revoked secure authority",
	"delivery parcel courier warehouse address shipment driver route package label customs return pickup stock",
	"hiring interview candidate offer contract onboarding salary vacation team manager training review holiday office",
	"phishing malware attachment suspicious link quarantine scanner infected ransomware sender spam alert victim macro",
}

// noteFiller are words that every subject uses.
const noteFiller = "the a on we it was after before customer team today again please check needs found which with " +
	"for because and still morning some they this ticket been could while first more other new problem said"

// notes fills the pile with short notes. Each takes its words at random, so no two are worded alike.
func (p *pile) notes() {
	filler := strings.Fields(noteFiller)
	for i := range clusterNotes {
		subject := i % len(noteSubjects)
		own := strings.Fields(noteSubjects[subject])
		var ws []string
		for range 24 + p.r.IntN(20) {
			switch p.r.IntN(10) {
			case 0, 1, 2:
				ws = append(ws, p.one(own...))
			case 3:
				ws = append(ws, p.one(strings.Fields(p.one(noteSubjects...))...))
			default:
				ws = append(ws, p.one(filler...))
			}
		}
		p.of, p.texts = append(p.of, subject), append(p.texts, strings.Join(ws, " ")+".")
	}
}
