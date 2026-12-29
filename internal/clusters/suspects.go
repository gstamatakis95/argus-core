// What the distances say against the groups. A document that is much farther from the centre than the others may not
// belong. A topic that falls into two clear halves may be two, and two clusters that are closer to each other than
// their own documents are may be one. These are hints for a person or a model to look at, and nothing is changed.

package clusters

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
)

const (
	mostSuspects  = 30
	mostMisfits   = 5    // documents of one suggestion
	checkedSize   = 5    // documents that a cluster has at least to be checked
	farOff        = 2.5  // standard deviations
	farAnyway     = 0.5  // the least distance of a misfit from the centre
	rareMisfit    = 0.1  // the largest share of a cluster that can be misfits
	twoHalves     = 0.25 // the separation of the halves of a topic that is to be split
	smallestHalf  = 0.2  // the share of its documents in the smaller half
	mostSplits    = 20   // topics that are tried
	halfSample    = 1000 // points of a topic that are tried
	nearlyOne     = 0.5  // the gap of two topics to join, as a share of the smaller spread
	aLittleWider  = 0.1  // how much wider a pattern may get when two are joined
	closerSplit   = 0.6  // the share of the distance at which a pattern is tried to fall apart
	mostPatternly = 200  // patterns that are checked, the largest ones
)

// suspect is a suggestion with what it takes to look into it.
type suspect struct {
	*pb.Suggestion
	strength float64
	kind     pb.Kind
	at       int
	other    int
	misfits  []string   // document ids
	halves   [][]string // the central document of each part
}

// suspects finds what may be wrong with the groups, the clearest first.
func (x *sight) suspects(ctx context.Context) ([]*suspect, error) {
	all := slices.Concat(x.topicMisfits(), x.topicSplits(), x.topicJoins(), x.patternMisfits(), x.patternSplits(),
		x.patternJoins())
	slices.SortStableFunc(all, func(a, b *suspect) int { return cmp.Compare(b.strength, a.strength) })
	all = all[:min(len(all), mostSuspects)]
	for _, s := range all {
		var err error
		s.Id, s.Kind, s.PinId = x.idOf(s.kind, s.at), s.kind, x.pinOf(s.kind, s.at)
		if s.Name, err = x.nameOf(ctx, s.kind, s.at); err != nil {
			return nil, err
		}
		if s.Advice != pb.Advice_ADVICE_JOIN {
			continue
		}
		s.OtherId = x.idOf(s.kind, s.other)
		s.PinId = cmp.Or(s.PinId, x.pinOf(s.kind, s.other))
		if s.OtherName, err = x.nameOf(ctx, s.kind, s.other); err != nil {
			return nil, err
		}
	}
	return all, x.showSuspects(ctx, all)
}

// showSuspects reads the documents that the suggestions name.
func (x *sight) showSuspects(ctx context.Context, all []*suspect) error {
	var ids []string
	for _, s := range all {
		ids = append(ids, s.misfits...)
		if s.kind == pb.Kind_KIND_PATTERN {
			ids = append(ids, slices.Concat(s.halves...)...)
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return err
	}
	for _, s := range all {
		for _, id := range s.misfits {
			d := body[id]
			s.Misfits = append(s.Misfits, &pb.Document{Id: id, Title: d.Name(), Date: d.Date,
				Line: grouping.Short(opening(id, d.Body).Quote, lineLong)})
		}
		if s.kind != pb.Kind_KIND_PATTERN {
			continue
		}
		for _, half := range s.halves {
			l := x.c.forest.Tell(body[half[0]].Body, x.c.wordingOf(x.c.present(half)), x.c.df)
			s.Parts = append(s.Parts, l.Name)
		}
	}
	return nil
}

// suspected starts a suggestion.
func suspected(a pb.Advice, kind pb.Kind, at int, strength float64, why string, args ...any) *suspect {
	return &suspect{Suggestion: &pb.Suggestion{Advice: a, Why: fmt.Sprintf(why, args...)}, strength: strength,
		kind: kind, at: at}
}

// outliers are the places of values that are much larger than the others, given how many documents each stands for.
func outliers(far []float64, texts []int) (at []int, strength float64) {
	n, sum, squares := 0.0, 0.0, 0.0
	for i, d := range far {
		w := float64(texts[i])
		n, sum, squares = n+w, sum+w*d, squares+w*d*d
	}
	mean := sum / max(1, n)
	sd := math.Sqrt(max(0, squares/max(1, n)-mean*mean))
	limit, held := max(farAnyway, mean+farOff*sd), 0
	for i, d := range far {
		if d > limit {
			at, held = append(at, i), held+texts[i]
			strength = max(strength, (d-mean)/max(sd, 0.05)/10)
		}
	}
	if float64(held) > rareMisfit*n {
		return nil, 0
	}
	slices.SortStableFunc(at, func(a, b int) int { return cmp.Compare(far[b], far[a]) })
	return at[:min(len(at), mostMisfits)], min(strength, 1)
}

// topicMisfits finds documents that are far from the centre of their topic.
func (x *sight) topicMisfits() []*suspect {
	var out []*suspect
	for t, d := range x.g.topics {
		if d.Texts < checkedSize {
			continue
		}
		far, texts := make([]float64, len(d.Points)), make([]int, len(d.Points))
		for i, p := range d.Points {
			far[i], texts[i] = d.Spread, x.g.points.Texts[p]
			if v := x.g.points.Vectors[p]; !v.Empty() {
				far[i] = 1 - v.Dot(d.Centre)
			}
		}
		at, strength := outliers(far, texts)
		if len(at) == 0 {
			continue
		}
		s := suspected(pb.Advice_ADVICE_MISFIT, pb.Kind_KIND_TOPIC, t, strength, "Much farther from the middle than "+
			"its other documents: %.2f, and those are at %.2f on average.", far[at[0]], d.Spread)
		for _, i := range at {
			s.misfits = append(s.misfits, x.c.central(x.c.base[d.Points[i]]))
		}
		out = append(out, s)
	}
	return out
}

// patternMisfits finds documents whose wording is far from that of their pattern.
func (x *sight) patternMisfits() []*suspect {
	var out []*suspect
	for i, p := range x.g.patterns[:min(len(x.g.patterns), mostPatternly)] {
		if p.Texts < checkedSize || len(p.Leaves) < 3 || len(p.Leaves) > halfSample {
			continue
		}
		far, texts := make([]float64, len(p.Leaves)), make([]int, len(p.Leaves))
		for k, l := range p.Leaves {
			far[k], texts[k] = x.c.forest.Between(p.Medoid, l), x.c.forest.Leaves[l].Texts
		}
		at, strength := outliers(far, texts)
		if len(at) == 0 {
			continue
		}
		s := suspected(pb.Advice_ADVICE_MISFIT, pb.Kind_KIND_PATTERN, i, strength, "%.0f%% of the wording is "+
			"different from the usual document of the pattern.", 100*far[at[0]])
		for _, k := range at {
			s.misfits = append(s.misfits, x.c.docs[x.c.newest[p.Leaves[k]]].id)
		}
		out = append(out, s)
	}
	return out
}

// topicSplits finds topics that fall into two clear halves.
func (x *sight) topicSplits() []*suspect {
	var out []*suspect
	for t, d := range x.g.topics[:min(len(x.g.topics), mostSplits)] {
		if d.Texts < 2*checkedSize || len(d.Points) < 2 {
			continue
		}
		own := grouping.Points{Dims: x.g.points.Dims}
		step := max(1, len(d.Points)/halfSample)
		var wordings [][]int32
		var at []int
		for i := 0; i < len(d.Points); i += step {
			p := d.Points[i]
			at = append(at, p)
			own.Vectors, own.Texts = append(own.Vectors, x.g.points.Vectors[p]), append(own.Texts, x.g.points.Texts[p])
			wordings = append(wordings, x.c.forest.Leaves[x.c.base[p].Medoid].Words)
		}
		centres := x.c.topicer.Centres(own, 2)
		if len(centres) < 2 {
			continue
		}
		of := own.Assign(centres)
		halves := grouping.Describe(own, of, 2)
		sep, ok := apartness(halves)
		if !ok {
			continue
		}
		s := suspected(pb.Advice_ADVICE_SPLIT, pb.Kind_KIND_TOPIC, t, sep, "Its documents fall into two groups that "+
			"are clearly apart (separation %.2f).", sep)
		words := grouping.TellingWords(wordings, own.Texts, of, 2, topicWords, x.c.forest.Words)
		for _, h := range halves {
			s.Parts = append(s.Parts, topicName(words[of[h.Points[0]]]))
			s.halves = append(s.halves, []string{x.c.central(x.c.base[at[h.Central]])})
		}
		out = append(out, s)
	}
	return out
}

// apartness is how clearly two halves are apart. ok is false when they are not, or when one is too small.
func apartness(halves []grouping.Topic) (float64, bool) {
	if len(halves) != 2 {
		return 0, false
	}
	a, b := halves[0], halves[1]
	n := float64(a.Texts + b.Texts)
	sep := (a.Separation*float64(a.Texts) + b.Separation*float64(b.Texts)) / n
	return sep, sep >= twoHalves && float64(b.Texts) >= smallestHalf*n
}

// patternSplits finds patterns that are several ones when wordings may differ less.
func (x *sight) patternSplits() []*suspect {
	parts := x.c.forest.Cut(x.g.distance * closerSplit)
	in := make([][]int, len(x.g.patterns))
	for i, p := range parts {
		of := x.g.patternOf[p.Medoid]
		in[of] = append(in[of], i)
	}
	var out []*suspect
	for i, own := range in[:min(len(in), mostPatternly)] {
		n := x.g.patterns[i].Texts
		own = slices.DeleteFunc(own, func(k int) bool {
			return parts[k].Texts < checkedSize || float64(parts[k].Texts) < smallestHalf*float64(n)
		})
		if len(own) < 2 {
			continue
		}
		gap := x.c.forest.Between(parts[own[0]].Medoid, parts[own[1]].Medoid)
		s := suspected(pb.Advice_ADVICE_SPLIT, pb.Kind_KIND_PATTERN, i, gap, "%d wordings that differ in %.0f%% of "+
			"their words are one pattern here.", len(own), 100*gap)
		for _, k := range own {
			s.halves = append(s.halves, []string{x.c.central(parts[k])})
		}
		out = append(out, s)
	}
	return out
}

// topicJoins finds topics whose centres are closer to each other than their documents are to them.
func (x *sight) topicJoins() []*suspect {
	var out []*suspect
	for t, d := range x.g.topics {
		if d.Nearest < 0 || d.Texts < checkedSize {
			continue
		}
		o := x.g.topics[d.Nearest]
		spread := min(d.Spread, o.Spread)
		if o.Texts < checkedSize || d.Gap >= nearlyOne*spread || o.Nearest == t && d.Nearest < t {
			continue
		}
		s := suspected(pb.Advice_ADVICE_JOIN, pb.Kind_KIND_TOPIC, t, 1-d.Gap/spread, "Their middles are only %.2f "+
			"apart, while their own documents are %.2f away from them on average.", d.Gap, spread)
		s.other = d.Nearest
		out = append(out, s)
	}
	return out
}

// patternJoins finds patterns that would be one if wordings could differ a little more.
func (x *sight) patternJoins() []*suspect {
	var out []*suspect
	for i, p := range x.g.patterns[:min(len(x.g.patterns), mostPatternly)] {
		if p.Nearest < 0 || p.Texts < checkedSize || p.Gap > x.g.distance+aLittleWider {
			continue
		}
		o := x.g.patterns[p.Nearest]
		if o.Texts < checkedSize || o.Nearest == i && p.Nearest < i {
			continue
		}
		s := suspected(pb.Advice_ADVICE_JOIN, pb.Kind_KIND_PATTERN, i, (1-p.Gap)/2, "They share %.0f%% of their "+
			"wording, just less than one pattern needs.", 100*(1-p.Gap))
		s.other = p.Nearest
		out = append(out, s)
	}
	return out
}

// words names the parts of a suggestion in one text.
func (s *suspect) words() string { return strings.Join(s.Parts, " | ") }
