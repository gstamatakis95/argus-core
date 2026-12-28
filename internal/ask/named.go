// The ids agents pass to the tools. An agent that gives a name in the place of an id is understood when only one thing
// has that name, and is told what there is when none has.

package ask

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// maxCompared is the most names that are compared letter by letter. In a larger graph only those
// that hold the word are.
const maxCompared = 5000

// idArgs are the arguments that hold an id, and the kind of thing each names.
var idArgs = []struct{ arg, kind string }{{"class_id", "class"}, {"property_id", "property"},
	{"subject_id", "entity"}, {"object_id", "entity"}, {"entity_id", "entity"}}

// Mean puts ids in the place of names in the arguments of a tool. The second result says what is wrong when a name is
// nobody's or that of several things.
func (a *Asker) Mean(ctx context.Context, raw []byte) ([]byte, string, error) {
	in := map[string]any{}
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return raw, "", nil
	}
	var lab *labels
	changed := false
	for _, x := range idArgs {
		said, _ := in[x.arg].(string)
		if said == "" {
			continue
		}
		if lab == nil {
			var err error
			if _, lab, err = a.labelsNow(ctx); err != nil {
				return nil, "", err
			}
		}
		id, why, err := a.meant(ctx, lab, x.kind, said)
		if why != "" || err != nil {
			return nil, why, err
		}
		if id != said {
			in[x.arg], changed = id, true
		}
	}
	if !changed {
		return raw, "", nil
	}
	out, err := json.Marshal(in)
	return out, "", err
}

// meant is labels.meant, for entities also of the past: an id that only old versions have is one.
func (a *Asker) meant(ctx context.Context, lab *labels, kind, said string) (string, string, error) {
	id, why := lab.meant(kind, said)
	if why == "" || kind != "entity" {
		return id, why, nil
	}
	vs, err := a.B.K.Store().VersionsOf(ctx, "entities", said)
	if len(vs) > 0 {
		return said, "", err
	}
	return "", why, err
}

// meant is the id of the thing of a kind that a text names, or why there is none.
func (l *labels) meant(kind, said string) (string, string) {
	if l.has(kind, said) {
		return said, ""
	}
	options := l.options(kind)
	n := textutil.NormName(said)
	var same []textutil.Option
	for _, o := range options {
		for _, name := range append([]string{o.Name}, o.Aliases...) {
			if textutil.NormName(name) == n {
				same = append(same, o)
				break
			}
		}
	}
	switch {
	case len(same) == 1:
		return same[0].ID, ""
	case len(same) > 1:
		names := make([]string, 0, 3)
		for _, o := range same[:min(len(same), 3)] {
			names = append(names, o.String())
		}
		return "", fmt.Sprintf("Several things are called %q. Use an id: %s.", said, strings.Join(names, ", "))
	}
	if kind == "entity" && len(options) > maxCompared {
		options = holding(options, n)
	}
	where := map[string]string{"entity": "search_entities finds entities by a part of their name.",
		"class": "get_ontology lists the classes.", "property": "get_ontology lists the properties."}[kind]
	offer := textutil.Offer
	if kind == "entity" {
		offer = textutil.Meant
	}
	where = cmp.Or(offer(said, options), where)
	return "", fmt.Sprintf("Unknown %s %q. %s", kind, said, where)
}

// holding are the options whose name holds a word.
func holding(options []textutil.Option, word string) []textutil.Option {
	var out []textutil.Option
	for _, o := range options {
		if strings.Contains(textutil.NormName(o.Name), word) {
			out = append(out, o)
		}
	}
	return out
}

// has tells whether an id is that of a thing of a kind, one that was merged or withdrawn included.
func (l *labels) has(kind, id string) bool {
	switch kind {
	case "class":
		_, ok := l.o.Class(id)
		return ok
	case "property":
		_, ok := l.o.Property(id)
		return ok
	}
	return l.ents[id] != nil
}

// options are the things of a kind that can be meant.
func (l *labels) options(kind string) []textutil.Option {
	var out []textutil.Option
	switch kind {
	case "class":
		for _, c := range l.o.ActiveClasses() {
			out = append(out, textutil.Option{Name: c.Label, ID: c.ID, Aliases: c.Aliases})
		}
	case "property":
		for _, p := range l.o.ActiveProperties("") {
			out = append(out, textutil.Option{Name: p.Label, ID: p.ID, Aliases: p.Aliases})
		}
	default:
		for _, id := range basic.SortedKeys(l.ents) {
			if e := l.ents[id]; store.Str(e, "status") == "active" {
				out = append(out, textutil.Option{Name: store.Str(e, "name"), ID: id,
					Aliases: store.Strings(e, "aliases")})
			}
		}
	}
	return out
}
