// The references suite: does a chat full of numbers and codes give a graph of things, or a pile of ids? It loads an
// invented chat the way the service does and checks that the kinds are found, that no id became a class, that every
// numbered thing is one entity however it is written, and that codes nobody talks about stay out. No model is called.

package evals

import (
	"context"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	refIncidents = 60
	refSeed      = 11
)

// refGates are what the graph of the chat must meet.
var refGates = []kgate{
	{"Classes that are an id", "id_classes", "<=", "0", true},
	{"Kinds of things found", "kinds_found", ">=", "1.0", true},
	{"Entities that stand for one thing only", "not_mixed", ">=", "1.0", true},
	{"Things that are one entity", "not_split", ">=", "0.95", false},
	{"Entities of the right class", "typed_right", ">=", "0.95", false},
	{"Entities that are a code nobody talks about", "idle_entities", "<=", "0", false},
	{"Questions whether two numbered things are the same", "needless_questions", "<=", "0", false},
}

// RunReferences loads the chat and scores the graph.
func RunReferences(ctx context.Context, env *pipeline.Env) (M, error) {
	w, err := env.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	chat := newRefChat(refIncidents, refSeed)
	be := slipping{Heuristic: extraction.NewHeuristic(), chat: chat}
	var ids []string
	for i, text := range chat.threads {
		id, err := w.Ing.Content(w.Ctx, "<p>"+strings.ReplaceAll(text, "\n", "</p><p>")+"</p>", "confluence_storage",
			fmt.Sprintf("thread-%d", i), "", nil)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	res, err := w.Discover(be, extraction.DefaultParams(), ids)
	if err != nil {
		return nil, err
	}
	if err := w.AcceptAll(res, "eval"); err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	if _, err := w.K.AfterPopulation(w.Ctx, nil); err != nil {
		return nil, err
	}
	m, err := chat.score(w)
	if err != nil {
		return nil, err
	}
	return gated(m, refGates), nil
}

// score compares the graph with what the chat means.
func (c *refChat) score(w *pipeline.World) (M, error) {
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	labels, coded := map[string]string{}, 0
	found := map[string]bool{}
	for _, cl := range o.ActiveClasses() {
		labels[cl.ID] = cl.Label
		found[cl.Label] = true
		coded += metrics.Int(strings.ContainsAny(cl.Label, "0123456789"))
	}
	kinds := 0
	for _, k := range refKinds {
		kinds += metrics.Int(found[k])
	}
	m := M{"id_classes": float64(coded), "kinds_found": float64(kinds) / float64(len(refKinds)),
		"classes": len(labels)}
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	c.entities(ents, labels, m)
	items, err := w.Rv.Items(w.Ctx, "duplicate")
	m["needless_questions"] = float64(len(items))
	return m, err
}

// entities scores the entities by the things their names mean.
func (c *refChat) entities(ents []store.Row, labels map[string]string, m M) {
	homes := map[*refThing]int{}
	idle, single, right := 0, 0, 0
	for _, e := range ents {
		of := map[*refThing]bool{}
		for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
			if t := c.means[n]; t != nil {
				of[t] = true
			}
		}
		idle += metrics.Int(c.idle[store.Str(e, "name")])
		single += metrics.Int(len(of) == 1)
		for t := range of {
			homes[t]++
			right += metrics.Int(len(of) == 1 && labels[store.Str(e, "class_id")] == t.kind)
		}
	}
	whole, things := 0, map[*refThing]bool{}
	for _, t := range c.means {
		if !things[t] {
			things[t] = true
			whole += metrics.Int(homes[t] == 1)
		}
	}
	n := float64(max(1, len(ents)-idle))
	m["entities"], m["things"], m["idle_entities"] = len(ents), len(things), float64(idle)
	m["not_mixed"], m["typed_right"] = float64(single)/n, float64(right)/n
	m["not_split"] = float64(whole) / float64(len(things))
}
