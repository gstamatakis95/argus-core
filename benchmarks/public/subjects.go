// Public texts that people sorted into subjects: a tree is drafted from some of them, and others are filed under it.
// The scores say how well the subjects agree with those of the people (B-cubed F1), at the top and at the lowest level.
//
//   - encyclopedia: DBpedia Classes, the first lines of Wikipedia articles, CC0. Two of its three levels are used.
//   - newsgroups: 20 Newsgroups, posts of 1993, no licence stated, so treat it as for research only. The subject line
//     is the title, and the other headers are left out.
//   - questions: Banking77 (Casanueva et al., 2020), one-line questions to a bank, CC BY 4.0. It has one level.

package public

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

const (
	// SubjectsLicense names the licences of the texts.
	SubjectsLicense = "CC0, CC BY 4.0, and none stated for 20 Newsgroups"

	encyclopediaURL = "https://huggingface.co/datasets/DeveloperOats/DBPedia_Classes/resolve/main/DBPEDIA_test.csv"
	newsgroupsURL   = "http://qwone.com/~jason/20Newsgroups/20news-bydate.tar.gz"
	questionsURL    = "https://raw.githubusercontent.com/PolyAI-LDN/task-specific-datasets/master/banking_data/" +
		"train.csv"
)

// Sorted is a text with the subjects that people gave it. Broad is empty where the texts have one level only.
type Sorted struct {
	Title, Body, Broad, Narrow string
}

// subjectSet is one set of texts, with what a person would type to have a tree of them.
type subjectSet struct {
	name string
	plan shape.Plan
	load func(ctx context.Context) ([]Sorted, error)
}

// subjectSets are the sets in the order of the report.
var subjectSets = []subjectSet{
	{"encyclopedia", shape.Plan{Name: "Kinds of things", Purpose: "What kind of thing each entry of an encyclopedia " +
		"describes", Depth: 2}, loadEncyclopedia},
	{"newsgroups", shape.Plan{Name: "Discussion topics", Purpose: "What each post is about, to route it to the right " +
		"discussion group", Depth: 2}, loadNewsgroups},
	{"questions", shape.Plan{Name: "Customer questions", Purpose: "What a customer of a bank needs help with",
		Depth: 2}, loadQuestions},
}

// SubjectTexts reads the texts of a set, encyclopedia, newsgroups or questions, in an order that a seed fixes.
func SubjectTexts(ctx context.Context, set string, seed int) ([]Sorted, error) {
	i := slices.IndexFunc(subjectSets, func(s subjectSet) bool { return s.name == set })
	if i < 0 {
		return nil, fmt.Errorf("there is no set %q", set)
	}
	all, err := subjectSets[i].load(ctx)
	r := rand.New(rand.NewPCG(uint64(seed), 1)) //nolint:gosec // it must repeat
	r.Shuffle(len(all), func(a, b int) { all[a], all[b] = all[b], all[a] })
	return all, err
}

// RunSubjects runs one set, or all without a setting. A tree is drafted from N texts, 2,000 when it is not set, and
// half as many are filed under it.
func RunSubjects(ctx context.Context, env *pipeline.Env, tools shape.Tools, o Options) (M, error) {
	n := o.N
	if n <= 0 {
		n = 2000
	}
	heads, trees := M{}, M{}
	for _, set := range subjectSets {
		if o.Setting != "" && o.Setting != set.name {
			continue
		}
		all, err := SubjectTexts(ctx, set.name, o.Seed)
		if err != nil {
			return nil, err
		}
		if len(all) < n+n/2 {
			return nil, fmt.Errorf("%s has %d texts, and %d are needed", set.name, len(all), n+n/2)
		}
		head, tree, err := scoreSubjects(ctx, env, tools, set.plan, all[:n], all[n:n+n/2])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", set.name, err)
		}
		o.Log(fmt.Sprintf("%s: %v", set.name, head))
		heads[set.name], trees[set.name] = head, tree
	}
	if len(heads) == 0 {
		return nil, fmt.Errorf("there is no set %q", o.Setting)
	}
	return M{"headline": heads, "trees": trees}, nil
}

// scoreSubjects drafts a tree, files the others, and returns the scores and the names in the tree.
func scoreSubjects(ctx context.Context, env *pipeline.Env, tools shape.Tools, plan shape.Plan, draft, later []Sorted) (
	M, []string, error) {
	ts := textsOf("d", draft)
	g, err := pipeline.GrowTree(ctx, env, tools, plan, ts)
	if err != nil {
		return nil, nil, err
	}
	filer, err := shape.Filers.Build(tools, env.Algorithms[shape.Filers.Name()], nil)
	if err != nil {
		return nil, nil, err
	}
	if err := g.Learn(ctx, filer, ts); err != nil {
		return nil, nil, err
	}
	places, err := filer.File(ctx, g.Tree, textsOf("l", later))
	if err != nil {
		return nil, nil, err
	}
	top, low := map[string]string{}, map[string]string{}
	broad, narrow := map[string]string{}, map[string]string{}
	var order []string
	filed := 0
	for i, x := range later {
		k := strconv.Itoa(i)
		order = append(order, k)
		broad[k], narrow[k] = x.Broad, x.Narrow
		up, at, ok := g.Placed(places[i])
		if !ok {
			up, at = -i-1, -i-1
		} else {
			filed++
		}
		top[k], low[k] = strconv.Itoa(up), strconv.Itoa(at)
	}
	out := M{"narrow": metrics.BCubed(low, narrow, order)["f1"], "filed": float64(filed) / float64(len(later))}
	if later[0].Broad != "" {
		out["broad"] = metrics.BCubed(top, broad, order)["f1"]
	}
	var names []string
	for _, s := range g.Tree.Subjects {
		names = append(names, strings.Join(g.Tree.Path(s.ID), " > "))
	}
	return out, names, nil
}

// textsOf are texts as the algorithms get them, without what people said about them.
func textsOf(prefix string, xs []Sorted) []shape.Text {
	out := make([]shape.Text, len(xs))
	for i, x := range xs {
		out[i] = shape.Text{ID: prefix + strconv.Itoa(i), Title: x.Title, Body: x.Body}
	}
	return out
}

// rowsOf reads a CSV file and leaves out its first line.
func rowsOf(ctx context.Context, name, url string) ([][]string, error) {
	raw, err := Fetch(ctx, name, url, false)
	if err != nil {
		return nil, err
	}
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, errors.Join(err, fmt.Errorf("%s cannot be read", name))
	}
	return rows[1:], nil
}

// loadEncyclopedia reads DBpedia Classes.
func loadEncyclopedia(ctx context.Context) ([]Sorted, error) {
	rows, err := rowsOf(ctx, "subjects/encyclopedia.csv", encyclopediaURL)
	out := make([]Sorted, len(rows))
	for i, r := range rows {
		out[i] = Sorted{Body: r[0], Broad: r[1], Narrow: r[2]}
	}
	return out, err
}

// loadQuestions reads Banking77.
func loadQuestions(ctx context.Context) ([]Sorted, error) {
	rows, err := rowsOf(ctx, "subjects/questions.csv", questionsURL)
	out := make([]Sorted, len(rows))
	for i, r := range rows {
		out[i] = Sorted{Body: r[0], Narrow: r[1]}
	}
	return out, err
}

// loadNewsgroups reads the posts. The name of a group is its narrow subject, and the first part of that the broad one.
func loadNewsgroups(ctx context.Context) ([]Sorted, error) {
	raw, err := Fetch(ctx, "subjects/newsgroups.tar", newsgroupsURL, true)
	if err != nil {
		return nil, err
	}
	var out []Sorted
	for files := tar.NewReader(bytes.NewReader(raw)); ; {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		parts := strings.Split(h.Name, "/")
		if h.Typeflag != tar.TypeReg || len(parts) != 3 {
			continue
		}
		post, err := io.ReadAll(files)
		if err != nil {
			return nil, err
		}
		if x := postOf(parts[1], latin(post)); strings.TrimSpace(x.Body) != "" {
			out = append(out, x)
		}
	}
}

// latin reads bytes as Latin-1, where each is a letter of its own.
func latin(b []byte) string {
	out := make([]rune, len(b))
	for i, c := range b {
		out[i] = rune(c)
	}
	return string(out)
}

// postOf takes a post apart. Lines that quote another post are left out.
func postOf(group, post string) Sorted {
	head, body, _ := strings.Cut(post, "\n\n")
	x := Sorted{Broad: strings.Split(group, ".")[0], Narrow: group}
	for l := range strings.Lines(head) {
		if s, ok := strings.CutPrefix(l, "Subject:"); ok {
			x.Title = strings.TrimSpace(strings.ReplaceAll(s, "Re:", ""))
		}
	}
	lines := slices.DeleteFunc(strings.Split(body, "\n"), func(l string) bool {
		return strings.HasPrefix(l, ">") || strings.HasPrefix(l, "|") || strings.HasSuffix(l, "writes:")
	})
	x.Body = strings.Join(lines, "\n")
	return x
}
