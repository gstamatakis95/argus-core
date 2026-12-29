// The taxonomies suite: does a tree that is drafted from texts have the right subjects, are new texts filed under them,
// and is a new subject found when texts about it arrive? The texts are invented notes on twelve narrow subjects under
// four broad ones, so the right tree is known. No model is called.

package evals

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

const (
	treeSeeds = 3
	treeNotes = 480 // that the tree is drafted from
	treeLater = 240 // that are filed under it afterwards
	treeNew   = 40  // on a subject that the tree does not have
)

// treeGates are what the tree must meet. The scores are B-cubed F1 against the right subjects.
var treeGates = []kgate{
	{"The broad subjects are right", "broad", ">=", "0.90", true},
	{"The narrow subjects are right", "narrow", ">=", "0.75", true},
	{"New notes are filed under the broad subject", "filed_broad", ">=", "0.90", true},
	{"New notes are filed under the narrow subject", "filed_narrow", ">=", "0.75", false},
	{"Nearly every new note is filed", "filed", ">=", "0.95", true},
	{"Notes on something else fit nowhere", "strangers", ">=", "0.90", true},
	{"They become a subject of their own", "found", ">=", "0.90", true},
	{"Names do not repeat the subject above", "repeats", "<=", "0.10", false},
}

// treeSubjects are the words of each broad subject, and of the three narrow ones under it.
var treeSubjects = [4][4]string{
	{"account user access administrator identity portal", "password reset expired forgotten login attempt lockout",
		"role permission group approval denied privilege owner",
		"token device authenticator phone code factor enrolment"},
	{"payment customer amount finance euro month", "invoice receipt vat number copy bookkeeping address",
		"refund return bank transfer waiting promised money", "subscription renewal cancel plan upgrade trial seat"},
	{"parcel order warehouse shipment sender recipient",
		"courier doorbell neighbour delivered missing signature street",
		"customs duty declaration border tariff broker clearance", "damaged broken box glass dented replacement photo"},
	{"server cluster operations monitoring region incident", "disk volume quota snapshot backup restore tape",
		"certificate handshake cipher expiry chain renewal authority",
		"latency queue timeout throughput spike saturation cache"},
}

// treeStranger are the words of a subject that comes later.
const treeStranger = "canteen lunch menu vegetarian soup allergy chef table salad dessert coffee tray"

// RunTaxonomies drafts a tree from each pile of notes and scores the mean.
func RunTaxonomies(ctx context.Context, env *pipeline.Env) (M, error) {
	m := M{}
	sums := map[string]float64{}
	for seed := range uint64(treeSeeds) {
		one, err := growTree(ctx, env, &pile{r: rand.New(rand.NewPCG(seed, 11))}) //nolint:gosec // it must repeat
		if err != nil {
			return nil, err
		}
		for k, v := range one {
			sums[k] += v / treeSeeds
			m[k] = sums[k]
		}
	}
	return gated(m, treeGates), nil
}

// growTree drafts one tree, files notes under it, and has it find a new subject.
func growTree(ctx context.Context, env *pipeline.Env, p *pile) (map[string]float64, error) {
	tools := shape.Tools{Group: core.TextGroups(nil)}
	plan := shape.Plan{Name: "Notes", Depth: 2}
	notes := p.leafNotes("n", treeNotes)
	c := shape.NewCorpus(notes, nil, tools.Group)
	build, err := shape.Builders.Build(tools, env.Algorithms[shape.Builders.Name()], nil)
	if err != nil {
		return nil, err
	}
	name, err := shape.Namers.Build(tools, env.Algorithms[shape.Namers.Name()], nil)
	if err != nil {
		return nil, err
	}
	top, err := build.Build(ctx, c, plan)
	if err != nil {
		return nil, err
	}
	if top, err = shape.Tidy(top, len(notes), plan.Depth); err != nil {
		return nil, err
	}
	if err := name.Name(ctx, c, plan, top); err != nil {
		return nil, err
	}
	broad, narrow := make([]int, treeNotes), make([]int, treeNotes)
	var subjects []shape.Subject
	var plant func(parent string, ns []*shape.Node, level int)
	plant = func(parent string, ns []*shape.Node, level int) {
		for _, n := range ns {
			id := strconv.Itoa(len(subjects) + 1)
			subjects = append(subjects, shape.Subject{ID: id, Parent: parent, Label: n.Label,
				Words: shape.ProfileIn(c, n.Texts)})
			for _, t := range n.Texts {
				if level == 0 {
					broad[t] = len(subjects)
				}
				narrow[t] = len(subjects)
			}
			plant(id, n.Under, level+1)
		}
	}
	plant("", top, 0)
	out := map[string]float64{"subjects": float64(len(subjects)), "broad": agreement(broad, p.over()),
		"narrow": agreement(narrow, p.of)}
	t := shape.NewTree(plan, subjects, c.Common, shape.FloorOf(c, top))
	return out, fileNotes(ctx, env, tools, t, p.r, out)
}

// fileNotes files later notes, and looks for a subject for those that fit nowhere.
func fileNotes(ctx context.Context, env *pipeline.Env, tools shape.Tools, t *shape.Tree, r *rand.Rand,
	out map[string]float64) error {
	filer, err := shape.Filers.Build(tools, env.Algorithms[shape.Filers.Name()], nil)
	if err != nil {
		return err
	}
	later := &pile{r: r}
	ts := later.leafNotes("l", treeLater)
	places, err := filer.File(ctx, t, ts)
	if err != nil {
		return err
	}
	docs, found := map[string][]string{}, 0
	broad, narrow := make([]int, len(ts)), make([]int, len(ts))
	for i, ps := range places {
		if len(ps) == 0 {
			broad[i], narrow[i] = -i-1, -i-1
			continue
		}
		found++
		at, _ := t.Get(ps[0].Subject)
		narrow[i], _ = strconv.Atoi(at.ID)
		for at.Parent != "" {
			at, _ = t.Get(at.Parent)
		}
		broad[i], _ = strconv.Atoi(at.ID)
		docs[ps[0].Subject] = append(docs[ps[0].Subject], ts[i].ID)
	}
	out["filed"] = float64(found) / float64(len(ts))
	out["filed_broad"], out["filed_narrow"] = agreement(broad, later.over()), agreement(narrow, later.of)
	out["repeats"] = shape.Measure(t, docs, len(ts)).Repeats

	strange, err := filer.File(ctx, t, later.strangers())
	if err != nil {
		return err
	}
	nowhere := 0
	for _, ps := range strange {
		if len(ps) == 0 {
			nowhere++
		}
	}
	out["strangers"] = float64(nowhere) / treeNew
	out["found"], err = newSubject(ctx, env, tools, t, docs, later)
	return err
}

// newSubject is the share of the strange notes that the subject suggested for them learns from.
func newSubject(ctx context.Context, env *pipeline.Env, tools shape.Tools, t *shape.Tree, docs map[string][]string,
	p *pile) (float64, error) {
	keeper, err := shape.Keepers.Build(tools, env.Algorithms[shape.Keepers.Name()], nil)
	if err != nil {
		return 0, err
	}
	name, err := shape.Namers.Build(tools, env.Algorithms[shape.Namers.Name()], nil)
	if err != nil {
		return 0, err
	}
	at, f := map[string]shape.Text{}, &shape.Findings{Tree: t, Docs: docs, All: treeLater + treeNew, Names: name,
		Seen: map[string]int{}}
	for _, x := range p.strangers() {
		at[x.ID], f.Unfiled = x, append(f.Unfiled, x.ID)
	}
	f.Read = func(_ context.Context, ids []string) ([]shape.Text, error) {
		var out []shape.Text
		for _, id := range ids {
			if x, ok := at[id]; ok {
				out = append(out, x)
			}
		}
		return out, nil
	}
	ideas, err := keeper.Look(ctx, f)
	if err != nil {
		return 0, err
	}
	best := 0
	for _, x := range ideas {
		for _, n := range x.New {
			best = max(best, len(n.Docs))
		}
	}
	return float64(best) / treeNew, nil
}

// leafNotes fills the pile with notes, each on one narrow subject, with words of the broad one and of others.
func (p *pile) leafNotes(prefix string, n int) []shape.Text {
	out := make([]shape.Text, n)
	filler := strings.Fields(noteFiller)
	for i := range out {
		leaf := i % (len(treeSubjects) * 3)
		s := treeSubjects[leaf/3]
		var ws []string
		for range 24 + p.r.IntN(20) {
			switch p.r.IntN(10) {
			case 0, 1:
				ws = append(ws, p.one(strings.Fields(s[0])...))
			case 2, 3:
				ws = append(ws, p.one(strings.Fields(s[1+leaf%3])...))
			case 4:
				if p.r.IntN(3) == 0 {
					other := treeSubjects[p.r.IntN(len(treeSubjects))]
					ws = append(ws, p.one(strings.Fields(other[p.r.IntN(4)])...))
				}
			default:
				ws = append(ws, p.one(filler...))
			}
		}
		out[i] = shape.Text{ID: prefix + strconv.Itoa(i), Body: strings.Join(ws, " ") + "."}
		p.of = append(p.of, leaf)
	}
	return out
}

// over is the broad subject of each note.
func (p *pile) over() []int {
	out := make([]int, len(p.of))
	for i, leaf := range p.of {
		out[i] = leaf / 3
	}
	return out
}

// strangers are notes on a subject that the tree does not have. They are the same every time.
func (*pile) strangers() []shape.Text {
	p := &pile{r: rand.New(rand.NewPCG(5, 11))} //nolint:gosec // it must repeat
	filler := strings.Fields(noteFiller)
	out := make([]shape.Text, treeNew)
	for i := range out {
		var ws []string
		for range 12 {
			ws = append(ws, p.one(strings.Fields(treeStranger)...), p.one(filler...), p.one(filler...))
		}
		out[i] = shape.Text{ID: "s" + strconv.Itoa(i), Body: strings.Join(ws, " ") + "."}
	}
	return out
}
