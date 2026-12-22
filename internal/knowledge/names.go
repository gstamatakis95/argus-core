// The names rules use for classes and properties. Ids are not readable and labels change, so each class and property
// gets a name made of its label the first time rules ask for it, and keeps it: a rule goes on when a label is changed.

package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// names maps ids to the names rules use, and back.
type names struct {
	of map[string]string
	id map[string]string
}

// newNames starts from the names that were given out.
func newNames(given map[string]string) *names {
	n := &names{of: map[string]string{}, id: map[string]string{}}
	for id, name := range given {
		n.of[id], n.id[name] = name, id
	}
	return n
}

// camel writes a label as one word in camel case. A label without Latin letters gives nothing.
func camel(label string, upper bool) string {
	var b strings.Builder
	start := upper
	for _, r := range label {
		switch {
		case r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r):
			start = b.Len() > 0 || upper
			continue
		case b.Len() == 0 && unicode.IsDigit(r):
			continue
		case b.Len() == 0 && !upper:
			r = unicode.ToLower(r)
		case start:
			r = unicode.ToUpper(r)
		}
		start = false
		b.WriteRune(r)
	}
	return b.String()
}

// give names a class or property that has no name yet, and says whether it did.
func (n *names) give(id, label string, upper bool) bool {
	if _, ok := n.of[id]; ok || id == "" {
		return false
	}
	base := camel(label, upper)
	if base == "" {
		base = id
	}
	name := base
	for i := 2; n.id[name] != ""; i++ {
		name = fmt.Sprintf("%s%d", base, i)
	}
	n.of[id], n.id[name] = name, id
	return true
}

// fill names everything in the ontology, in the order of the ids, and says whether anything was new.
func (n *names) fill(o Ontology) bool {
	added := false
	for _, id := range slices.Sorted(slices.Values(o.Classes())) {
		c, _ := o.Class(id)
		added = n.give(id, c.Label, true) || added
	}
	ps := o.Properties()
	slices.SortFunc(ps, func(a, b Property) int { return strings.Compare(a.ID, b.ID) })
	for _, p := range ps {
		added = n.give(p.ID, p.Label, false) || added
	}
	return added
}

// call is the name for an id, the id itself when it has none.
func (n *names) call(id string) string {
	if name, ok := n.of[id]; ok {
		return name
	}
	return id
}

// all is the names of some ids.
func (n *names) all(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = n.call(id)
	}
	return out
}

// find is the id behind a name.
func (n *names) find(name string) string {
	if id, ok := n.id[name]; ok {
		return id
	}
	return name
}

// readNames reads the names that were given out.
func (k *Knowledge) readNames(ctx context.Context) (*names, error) {
	rows, err := k.st.Rows(ctx, ruleSets, store.Query{Where: expr.Eq("id", setNames)})
	if err != nil || len(rows) == 0 {
		return newNames(nil), err
	}
	b, err := json.Marshal(rows[0]["defs"])
	if err != nil {
		return nil, err
	}
	given := map[string]string{}
	if err := json.Unmarshal(b, &given); err != nil {
		return nil, err
	}
	return newNames(given), nil
}

// words gives the names for the ontology as it is now, without keeping new ones.
func (k *Knowledge) words(ctx context.Context, o Ontology) (*names, error) {
	have, err := k.published(ctx)
	if err != nil {
		return nil, err
	}
	n := newNames(maps.Clone(have.names))
	n.fill(o)
	return n, nil
}

// keepNames gives a name to everything that has none and keeps them.
func (k *Knowledge) keepNames(ctx context.Context, o Ontology) (*names, error) {
	n, err := k.readNames(ctx)
	if err != nil || !n.fill(o) {
		return n, err
	}
	err = k.st.Exclusive(ctx, "rules", func(ctx context.Context) error {
		if n, err = k.readNames(ctx); err != nil || !n.fill(o) {
			return err
		}
		return k.putSet(ctx, setNames, n.of)
	})
	return n, err
}
