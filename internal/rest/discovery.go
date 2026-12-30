// How the workbench shows the ways to find the ontology: which one the namespace uses, what else there is, and which
// one a run or a change set came from.

package rest

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
)

// discoveryView is what the overview shows of discovery: the method the next run uses, those there are, the standard
// one first, and the last run.
type discoveryView struct {
	Chosen  string         `json:"chosen"`
	Methods []discoveryWay `json:"methods"`
	Last    *discoveryLast `json:"last"`
}

// discoveryWay is one method a person can pick.
type discoveryWay struct {
	Name string `json:"name"`
	algo.Label
	Doc string `json:"doc"`
}

// discoveryLast is the last discovery run. Method is nil for a run that failed before it was done.
type discoveryLast struct {
	Status string `json:"status"`
	At     string `json:"at"`
	Method any    `json:"method"`
}

// discovery describes discovery in the context's namespace.
func (g *API) discovery(ctx context.Context) (*discoveryView, error) {
	out := &discoveryView{Chosen: kset.Algorithm(ctx, extraction.Discoveries.Name()).Name}
	for _, a := range extraction.Discoveries.Algorithms() {
		out.Methods = append(out.Methods, discoveryWay{Name: a.Name, Label: a.Label, Doc: a.Doc})
		if a.Default && out.Chosen == "" {
			out.Chosen = a.Name
		}
	}
	run, err := g.d.Extraction.LastRun(ctx, "discovery")
	if err != nil || run == nil {
		return out, err
	}
	at := store.Str(run, "finished_at")
	if at == "" {
		at = store.Str(run, "started_at")
	}
	out.Last = &discoveryLast{Status: store.Str(run, "status"), At: at, Method: methodOf(run)}
	return out, nil
}

// methodOf is the title of the discovery method that made a run or a change set, nil when it is not known: a person's
// change has none, and neither has what was found before the method was recorded.
func methodOf(r store.Row) any {
	name, _ := store.Map(r, "stats")["algorithm"].(string)
	if name == "" {
		return nil
	}
	for _, a := range extraction.Discoveries.Algorithms() {
		if a.Name == name {
			return a.Title
		}
	}
	return name
}
