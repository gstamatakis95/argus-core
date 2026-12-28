// Which entities people said are not one. A rule keeps the key of one name and the id of the other entity, and there is
// a rule for each side.

package knowledge

import (
	"context"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// KeptApart is every pair of the key of a name (textutil.EntityKey) and the id of the entity that the name never means.
func (k *Knowledge) KeptApart(ctx context.Context) (map[[2]string]bool, error) {
	rules, err := k.review.ActiveRules(ctx, "cannot_link")
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	ids := make([]string, len(rules))
	for i, r := range rules {
		ids[i] = store.Str(r.Payload, "b")
	}
	rows, err := k.rows(ctx, Entities, expr.In("id", ids...))
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, e := range rows {
		names[store.Str(e, "id")] = store.Str(e, "name")
	}
	return ApartIn(rules, func(id string) string { return names[id] }), nil
}

// ApartIn is KeptApart for some cannot_link rules and the names of the entities by id. Rules from before signs counted
// in names have a key without them. The rule of the other side says which entity such a key was made for, so its name
// gives the key of today.
func ApartIn(rules []Rule, name func(id string) string) map[[2]string]bool {
	out, others := map[[2]string]bool{}, map[string][]string{}
	for _, r := range rules {
		a, b := store.Str(r.Payload, "a"), store.Str(r.Payload, "b")
		out[[2]string{a, b}] = true
		others[unsigned(a)] = append(others[unsigned(a)], b)
	}
	for _, r := range rules {
		a, b := store.Str(r.Payload, "a"), store.Str(r.Payload, "b")
		for _, id := range others[unsigned(name(b))] {
			if n := name(id); n != "" && unsigned(n) == unsigned(a) {
				out[[2]string{textutil.EntityKey(n), b}] = true
			}
		}
	}
	return out
}

// unsigned is the key of a name as it was before signs counted.
func unsigned(name string) string {
	return strings.ReplaceAll(textutil.NormName(name), " ", "")
}
