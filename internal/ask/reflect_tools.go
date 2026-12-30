// The tools of Reflect. They read the graph and the documents the way the rest of Ask does, within the options and the
// times of the question, whatever the model asks for: nothing learned after the moment of knowledge asked about is
// found, and nothing that did not hold on a day set by hand. What they find gets the next numbers.

package ask

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

//go:embed reflect_tools.json
var reflectToolsJSON []byte

// reflectTools are the descriptions and arguments of the tools, by name.
var reflectTools = func() map[string]struct {
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
} {
	var out map[string]struct {
		Description string         `json:"description"`
		InputSchema map[string]any `json:"input_schema"`
	}
	if err := json.Unmarshal(reflectToolsJSON, &out); err != nil {
		panic(err)
	}
	return out
}()

const (
	entityFacts = 40 // how many facts about one entity are read at once
	inPeriod    = 3  // how many times more is searched when a period narrows what was found
)

// toolbox is what the model of one answer works with.
type toolbox struct {
	r    *run
	e    *evidence
	said verdict

	searched bool
	thorough bool // send an answer back once that says something is missing before anything was searched for
}

// asked are the arguments of all tools.
type asked struct {
	Query  string `json:"query"`
	Entity string `json:"entity"`
	From   string `json:"from"`
	To     string `json:"to"`
	Source int    `json:"source"`
}

// sorry is what a tool tells the model when it cannot do what was asked.
type sorry string

// Error is the text.
func (s sorry) Error() string { return string(s) }

// tool is a tool under its description.
func (t *toolbox) tool(name string,
	run func(context.Context, json.RawMessage) (agentloop.Result, error)) agentloop.Tool {
	d := reflectTools[name]
	return agentloop.Tool{Name: name, Description: d.Description, Input: d.InputSchema, Run: run}
}

// tools are the tools for the kinds of sources the options allow.
func (t *toolbox) tools() []agentloop.Tool {
	var out []agentloop.Tool
	if yes(t.r.req.Facts, true) {
		out = append(out, t.reading("search_facts", t.searchFacts))
	}
	if yes(t.r.req.Passages, true) {
		out = append(out, t.reading("search_passages", t.searchPassages), t.reading("read_around", t.readAround))
	}
	if yes(t.r.req.Facts, true) || yes(t.r.req.Summaries, true) || yes(t.r.req.Inferred, true) {
		out = append(out, t.reading("read_entity", t.readEntity))
	}
	return out
}

// reading is a tool that finds sources. It shows the new ones in full and the others by number.
func (t *toolbox) reading(name string, find func(asked) ([]int, error)) agentloop.Tool {
	return t.tool(name, func(_ context.Context, raw json.RawMessage) (agentloop.Result, error) {
		var in asked
		if err := json.Unmarshal(raw, &in); err != nil {
			return agentloop.Result{Text: "The arguments do not fit: " + err.Error(), Failed: true}, nil
		}
		before := len(t.r.cites.list)
		t.e.left, t.searched = 0, true
		ns, err := find(in)
		var no sorry
		if errors.As(err, &no) || errors.Is(err, fault.ErrInvalid) {
			return agentloop.Result{Text: err.Error(), Failed: true}, nil
		}
		if err != nil {
			return agentloop.Result{}, err
		}
		ns = unique(ns)
		return agentloop.Result{Text: t.e.found(ns, before), Detail: t.e.shown(ns)}, nil
	})
}

// found words what a tool found: new sources in full, those from before by number.
func (e *evidence) found(ns []int, before int) string {
	var rows, again []string
	for _, n := range ns {
		if n > before {
			rows = append(rows, e.row(e.r.cites.list[n-1]))
		} else {
			again = append(again, fmt.Sprintf("[%d]", n))
		}
	}
	if len(again) > 0 {
		rows = append(rows, "Found again: "+strings.Join(again, " "))
	}
	if e.left > 0 {
		rows = append(rows, fmt.Sprintf("%d more were found, but there is no room left to show them.", e.left))
	}
	if len(rows) == 0 {
		return "Nothing found."
	}
	return strings.Join(rows, "\n")
}

// period reads the days of a call.
func (in asked) period() (string, string, error) {
	from, err := bitemporal.NormTime(in.From)
	if err != nil {
		return "", "", sorry(err.Error())
	}
	to, err := bitemporal.NormTime(in.To)
	if err != nil {
		return "", "", sorry(err.Error())
	}
	return isoDate(from), isoDate(to), nil
}

// entity finds the entity a name stands for.
func (t *toolbox) entity(name string) (factview.Entity, error) {
	u := t.r.lx.understand(name, nil, nil, nil)
	if len(u.Entities) > 0 {
		return u.Entities[0], nil
	}
	if len(u.Ambiguous) > 0 {
		var names []string
		for _, o := range u.Ambiguous[0].Options {
			names = append(names, fmt.Sprintf("%s (%s)", o.Name, o.Class))
		}
		return factview.Entity{}, sorry(fmt.Sprintf("%q could be several things: %s. Give the full name.", name,
			strings.Join(names, ", ")))
	}
	return factview.Entity{}, sorry(fmt.Sprintf("Nothing on record is called %q. Search without the entity instead.",
		name))
}

// searchFacts finds facts.
func (t *toolbox) searchFacts(in asked) ([]int, error) {
	from, to, err := in.period()
	if err != nil {
		return nil, err
	}
	filters := map[string]any{}
	if in.Entity != "" {
		x, err := t.entity(in.Entity)
		if err != nil {
			return nil, err
		}
		filters["ends"] = x.ID
	}
	most := basic.LimitOr(t.r.req.MaxFacts, reflectFacts)
	limit := most
	if from != "" || to != "" {
		limit *= inPeriod
	}
	fs, err := t.r.foundFacts(in.Query, limit, filters, t.r.within())
	if err != nil {
		return nil, err
	}
	fs = slices.DeleteFunc(fs, func(f Fact) bool { return !overlapsWindow(f, from, to) })
	return t.e.facts(fs[:min(most, len(fs))], "found"), nil
}

// searchPassages finds passages.
func (t *toolbox) searchPassages(in asked) ([]int, error) {
	from, to, err := in.period()
	if err != nil {
		return nil, err
	}
	most := basic.LimitOr(t.r.req.MaxPassages, reflectPassages)
	limit := most
	if from != "" || to != "" {
		limit *= inPeriod
	}
	hits, dates, err := t.r.foundPassages(in.Query, limit, t.r.within())
	if err != nil {
		return nil, err
	}
	if from != "" || to != "" {
		hits = slices.DeleteFunc(hits, func(x map[string]any) bool {
			day := isoDate(dates[loose.String(x["doc_id"])])
			return day == "" || day < from || to != "" && day >= to
		})
	}
	return t.e.hits(hits[:min(most, len(hits))], dates), nil
}

// readEntity reads what is known about one entity: its summary, what follows about it, and its facts by their time.
func (t *toolbox) readEntity(in asked) ([]int, error) {
	x, err := t.entity(in.Entity)
	if err != nil {
		return nil, err
	}
	var out []int
	if yes(t.r.req.Summaries, true) {
		cs, err := t.r.summaries([]string{x.ID})
		if err != nil {
			return nil, err
		}
		out = append(out, t.e.others(cs)...)
	}
	if yes(t.r.req.Inferred, true) {
		cs, err := t.r.inferred([]string{x.ID})
		if err != nil {
			return nil, err
		}
		out = append(out, t.e.others(cs)...)
	}
	if !yes(t.r.req.Facts, true) {
		return out, nil
	}
	state := "all"
	if t.r.wall() != "" {
		state = "live"
	}
	fs, err := t.r.rd.facts(t.r.ctx, t.r.wall(), t.r.tx, state, 0, search.FactQuery{EntityID: x.ID})
	if err != nil {
		return nil, err
	}
	fs = uniq(fs, usable)
	sortFacts(fs, func(a, b Fact) bool { return score(a, t.r.u, t.r.kw) > score(b, t.r.u, t.r.kw) })
	most := basic.LimitOr(t.r.req.MaxFacts, entityFacts)
	t.e.left += max(0, len(fs)-most)
	fs = fs[:min(most, len(fs))]
	sortFacts(fs, func(a, b Fact) bool { return a.ValidFrom < b.ValidFrom })
	if fs, err = t.r.quotedThen(fs); err != nil {
		return nil, err
	}
	return append(out, t.e.facts(fs, "found")...), nil
}

// readAround reads the passages next to a source.
func (t *toolbox) readAround(in asked) ([]int, error) {
	if in.Source < 1 || in.Source > len(t.r.cites.list) {
		return nil, sorry(fmt.Sprintf("There is no source %d.", in.Source))
	}
	c := t.r.cites.list[in.Source-1]
	if len(c.Evidence) == 0 {
		return nil, sorry(fmt.Sprintf("Source %d has no text around it.", in.Source))
	}
	q, x := c.Evidence[0], t.r.rd.x
	ctx := store.WithView(t.r.ctx, bitemporal.Point{TxAt: t.r.tx})
	got, err := x.Docs.Passages(ctx, []string{q.DocID}, false)
	if errors.Is(err, documents.ErrUnsupported) {
		return nil, sorry("The documents of that time cannot be read.")
	}
	if err != nil {
		return nil, err
	}
	dates, err := x.Dates(ctx, []string{q.DocID})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(got, func(a, b documents.Passage) int { return a.Idx - b.Idx })
	at := slices.IndexFunc(got, func(p documents.Passage) bool { return p.Start <= q.Start && q.Start < p.End })
	if at < 0 {
		return nil, sorry(fmt.Sprintf("The text around source %d is not there any more.", in.Source))
	}
	var rows []map[string]any
	for _, p := range got[max(0, at-1):min(len(got), at+2)] {
		rows = append(rows, map[string]any{"id": p.ID, "doc_id": p.DocID, "start": p.Start, "text": p.Text,
			"table_header": p.TableHeader, "label": string(q.DocTitle)})
	}
	return t.e.hits(rows, dates), nil
}
