// DialogRE (Yu et al., ACL 2020): relation extraction from multi-party dialogue, 36 relation types. Licence:
// "intended for non-commercial research purpose only"; the data is downloaded for evaluation, never
// redistributed. The standard setting gives the argument pairs of each dialogue (targeted extraction); the
// end_to_end setting reads the dialogue with the schema only and projects its triples on the pairs. Both are
// scored with micro F1 over the 36 relations.

package public

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/metrics"
)

// dialogreURL is where the dataset's splits live.
const dialogreURL = "https://raw.githubusercontent.com/nlpdata/dialogre/master/data_v2/en/data/%s.json"

// DialogRELicense is the dataset's licence.
const DialogRELicense = "non-commercial research only"

// dialogreRels are the relations: label, definition, domain, range, literal object allowed, inverse, symmetric.
var dialogreRels = []Relation{
	{ID: "per:positive_impression", Label: "has positive impression of", Domain: "person", Range: "thing",
		Literal:    true,
		Definition: "The person likes, admires or praises the other person, place, organization or thing."},
	{ID: "per:negative_impression", Label: "has negative impression of", Domain: "person", Range: "thing",
		Literal:    true,
		Definition: "The person dislikes, criticises or is annoyed by the other person, place or thing."},
	{ID: "per:acquaintance", Label: "acquaintance of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people know each other without being friends or family."},
	{ID: "per:alumni", Label: "schoolmate of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people went to the same school or college."},
	{ID: "per:boss", Label: "boss is", Domain: "person", Range: "person", InverseOf: "per:subordinate",
		Definition: "The second person is the boss or manager of the first person."},
	{ID: "per:subordinate", Label: "subordinate is", Domain: "person", Range: "person", InverseOf: "per:boss",
		Definition: "The second person works under the first person."},
	{ID: "per:client", Label: "client is", Domain: "person", Range: "person",
		Definition: "The second person is a client or customer of the first person."},
	{ID: "per:dates", Label: "went on a date with", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people went on a date (without being a couple)."},
	{ID: "per:friends", Label: "friend of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are friends."},
	{ID: "per:girl/boyfriend", Label: "girlfriend or boyfriend of", Domain: "person", Range: "person",
		Symmetric: true, Definition: "The two people are or were a romantic couple, not married."},
	{ID: "per:neighbor", Label: "neighbor of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people live next to each other."},
	{ID: "per:roommate", Label: "roommate of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people share or shared a flat or room."},
	{ID: "per:children", Label: "child is", Domain: "person", Range: "person", InverseOf: "per:parents",
		Definition: "The second person is a son or daughter of the first person."},
	{ID: "per:other_family", Label: "other family member of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are relatives other than parent, child, sibling or spouse " +
			"(cousin, aunt, grandparent, in-law)."},
	{ID: "per:parents", Label: "parent is", Domain: "person", Range: "person", InverseOf: "per:children",
		Definition: "The second person is the mother or father of the first person."},
	{ID: "per:siblings", Label: "sibling of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are brothers or sisters."},
	{ID: "per:spouse", Label: "spouse of", Domain: "person", Range: "person", Symmetric: true,
		Definition: "The two people are or were married to each other."},
	{ID: "per:place_of_residence", Label: "lives in", Domain: "person", Range: "place",
		InverseOf: "gpe:residents_of_place", Definition: "The person lives or lived in the place."},
	{ID: "per:visited_place", Label: "visited", Domain: "person", Range: "place",
		InverseOf: "gpe:visitors_of_place", Definition: "The person has been to or is at the place."},
	{ID: "gpe:residents_of_place", Label: "has resident", Domain: "place", Range: "person",
		InverseOf: "per:place_of_residence", Definition: "The person lives or lived in the place (place first)."},
	{ID: "gpe:visitors_of_place", Label: "has visitor", Domain: "place", Range: "person",
		InverseOf: "per:visited_place", Definition: "The person has been to the place (place first)."},
	{ID: "per:origin", Label: "origin", Domain: "person", Range: "thing", Literal: true,
		Definition: "The nationality, ethnicity or place the person comes from."},
	{ID: "per:employee_or_member_of", Label: "employee or member of", Domain: "person", Range: "organization",
		InverseOf: "org:employees_or_members", Definition: "The person works for or belongs to the organization."},
	{ID: "org:employees_or_members", Label: "has employee or member", Domain: "organization", Range: "person",
		InverseOf:  "per:employee_or_member_of",
		Definition: "The person works for or belongs to the organization (organization first)."},
	{ID: "per:schools_attended", Label: "attended school", Domain: "person", Range: "organization",
		InverseOf: "org:students", Definition: "The person studies or studied at the school or university."},
	{ID: "org:students", Label: "has student", Domain: "organization", Range: "person",
		InverseOf: "per:schools_attended", Definition: "The person studies or studied at the school (school first)."},
	{ID: "per:works", Label: "created work", Domain: "person", Range: "thing", Literal: true,
		Definition: "A work the person made, wrote, performed in or produced (a song, book, film, play, show)."},
	{ID: "per:age", Label: "age", Domain: "person", Range: "thing", Literal: true,
		Definition: "The age of the person."},
	{ID: "per:date_of_birth", Label: "date of birth", Domain: "person", Range: "thing", Literal: true,
		Definition: "The birthday or birth date of the person."},
	{ID: "per:major", Label: "major", Domain: "person", Range: "thing", Literal: true,
		Definition: "The subject the person studies or studied at college."},
	{ID: "per:place_of_work", Label: "place of work", Domain: "person", Range: "thing", Literal: true,
		Definition: "The place or business where the person works (a cafe, a hospital, a museum)."},
	{ID: "per:title", Label: "title", Domain: "person", Range: "thing", Literal: true,
		Definition: "A job title, profession, role or form of address the person holds or is called by " +
			"(doctor, waitress, Mr., boss, actor)."},
	{ID: "per:alternate_names", Label: "also called", Domain: "person", Range: "thing", Literal: true,
		Symmetric: true, Definition: "Another name, nickname, pet name or the real name of the same person. " +
			"A speaker label such as 'Speaker 2' and the name that speaker goes by are alternate names of each other."},
	{ID: "per:pet", Label: "pet is", Domain: "person", Range: "thing", Literal: true,
		Definition: "The second argument is a pet animal of the person."},
	{ID: "gpe:births_in_place", Label: "birthplace of", Domain: "place", Range: "person",
		InverseOf: "per:place_of_birth", Definition: "The person was born in the place (place first)."},
	{ID: "per:place_of_birth", Label: "born in", Domain: "person", Range: "place",
		InverseOf: "gpe:births_in_place", Definition: "The person was born in the place."},
}

// DialogRESchema is the DialogRE relation inventory as an ontology.
func DialogRESchema() *Schema {
	return &Schema{Root: "thing", Relations: dialogreRels, Classes: []Class{
		{ID: "thing", Label: "thing",
			Definition: "Anything that can be an argument: a name, a title, a value, an object."},
		{ID: "person", Label: "person", Definition: "A person, including a speaker of the dialogue.", Parent: "thing"},
		{ID: "organization", Label: "organization", Definition: "A company, school, team or other organization.",
			Parent: "thing"},
		{ID: "place", Label: "place", Definition: "A city, country, region or other geopolitical place.",
			Parent: "thing"}}}
}

// DocPairs are one dialogue's argument pairs.
type DocPairs struct {
	ID    string     `json:"id"`
	Pairs []PairGold `json:"pairs"`
}

// PairGold is one argument pair of a dialogue with its gold relations.
type PairGold struct {
	X string   `json:"x"`
	Y string   `json:"y"`
	R []string `json:"r"`
}

// dialogreItem is one dialogue of the dataset: its turns and its argument pairs.
type dialogreItem struct {
	id    string
	turns []string
	inst  []struct {
		X string   `json:"x"`
		Y string   `json:"y"`
		R []string `json:"r"`
	}
}

// splitTurn reads "Speaker: text" when the colon comes early, the way the dataset writes turns.
func splitTurn(t string) map[string]string {
	head := []rune(t)
	if len(head) > 40 {
		head = head[:40]
	}
	if strings.Contains(string(head), ":") {
		sp, tx, _ := strings.Cut(t, ":")
		return map[string]string{"speaker": strings.TrimSpace(sp), "text": strings.TrimSpace(tx)}
	}
	return map[string]string{"speaker": "Unknown", "text": t}
}

// parseDialogRE reads the dataset file: a list of [turns, instances].
func parseDialogRE(raw [][2]json.RawMessage, split string) ([]dialogreItem, error) {
	items := make([]dialogreItem, len(raw))
	for i, d := range raw {
		items[i].id = fmt.Sprintf("dialogre-%s-%d", split, i)
		if err := json.Unmarshal(d[0], &items[i].turns); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(d[1], &items[i].inst); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// LoadDialogRE reads a sample of a split: the documents and, per document, the gold argument pairs.
func LoadDialogRE(ctx context.Context, split string, n, seed int, focus bool) ([]*Doc, []DocPairs, error) {
	var raw [][2]json.RawMessage
	if err := fetchJSON(ctx, "dialogre/v2_"+split+".json", fmt.Sprintf(dialogreURL, split), false, &raw); err != nil {
		return nil, nil, err
	}
	items, err := parseDialogRE(raw, split)
	if err != nil {
		return nil, nil, err
	}
	var docs []*Doc
	var gold []DocPairs
	for _, it := range StableSample(items, n, seed, func(x dialogreItem) string { return x.id }) {
		d := &Doc{ID: it.id, Kind: "transcript"}
		for _, t := range it.turns {
			d.Turns = append(d.Turns, splitTurn(t))
		}
		args := map[string]bool{}
		dp := DocPairs{ID: it.id}
		for _, in := range it.inst {
			args[in.X], args[in.Y] = true, true
			if focus {
				d.FocusPairs = append(d.FocusPairs, [2]string{in.X, in.Y})
			}
			dp.Pairs = append(dp.Pairs, PairGold{X: in.X, Y: in.Y, R: without(in.R, "unanswerable")})
		}
		gold = append(gold, dp)
		if focus {
			d.Focus = sortedSet(args)
		}
		docs = append(docs, d)
	}
	return docs, gold, nil
}

// without is the sorted set of xs less one value.
func without(xs []string, drop string) []string {
	set := map[string]bool{}
	for _, x := range xs {
		if x != drop {
			set[x] = true
		}
	}
	return sortedSet(set)
}

// sortedSet lists a set in order.
func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unionFind joins name keys.
type unionFind map[string]string

// find is a key's representative.
func (u unionFind) find(x string) string {
	for {
		r, ok := u[x]
		if !ok {
			u[x] = x
			return x
		}
		if r == x {
			return x
		}
		x = r
	}
}

// identityClosure applies "also called" facts: two names of one person share every other fact (what entity
// resolution does with an alias). Names are merged only through those facts.
func identityClosure(ps []Pred) []Pred {
	u := unionFind{}
	for _, p := range ps {
		if p.P != "per:alternate_names" {
			continue
		}
		for _, a := range p.S {
			for _, b := range p.O {
				if NK(a) != "" && NK(b) != "" {
					rb := u.find(NK(b))
					u[u.find(NK(a))] = rb
				}
			}
		}
	}
	group := map[string]map[string]bool{}
	for k := range u {
		r := u.find(k)
		if group[r] == nil {
			group[r] = map[string]bool{}
		}
		group[r][k] = true
	}
	widen := func(ns []string) []string {
		out := map[string]bool{}
		for _, n := range ns {
			out[n] = true
			if _, ok := u[NK(n)]; ok {
				for k := range group[u.find(NK(n))] {
					out[k] = true
				}
			}
		}
		return sortedSet(out)
	}
	out := make([]Pred, len(ps))
	for i, p := range ps {
		q := p
		q.S, q.O = widen(p.S), widen(p.O)
		out[i] = q
	}
	return out
}

// assertedAbove keeps the asserted facts at or above a confidence.
func assertedAbove(ps []Pred, minConf float64) []Pred {
	var out []Pred
	for _, p := range ps {
		if p.Status == "asserted" && p.Confidence >= minConf {
			out = append(out, p)
		}
	}
	return out
}

// relCount counts one relation's true positives, predictions and gold.
type relCount [3]float64

// pairRelations are the relations predicted for one argument pair.
func pairRelations(ps []Pred, g PairGold) map[string]bool {
	got := map[string]bool{}
	for _, p := range ps {
		if NamesMatch(p.S, []string{g.X}) && NamesMatch(p.O, []string{g.Y}) {
			got[p.P] = true
		}
	}
	return got
}

// tally adds one pair's relations to the per-relation counts and returns tp, predicted and gold.
func tally(perRel map[string]*relCount, got, want map[string]bool) (float64, float64, float64) {
	var tp float64
	for r := range got {
		if want[r] {
			tp++
		}
	}
	for r := range unionSet(got, want) {
		c := perRel[r]
		if c == nil {
			c = &relCount{}
			perRel[r] = c
		}
		c[0] += b2f(got[r] && want[r])
		c[1] += b2f(got[r])
		c[2] += b2f(want[r])
	}
	return tp, float64(len(got)), float64(len(want))
}

// unionSet is the union of two sets.
func unionSet(a, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// b2f is 1 for true.
func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// setOf makes a set.
func setOf(xs []string) map[string]bool {
	out := map[string]bool{}
	for _, x := range xs {
		out[x] = true
	}
	return out
}

// sameSet says whether two sets are equal.
func sameSet(a, b map[string]bool) bool {
	return len(a) == len(b) && len(unionSet(a, b)) == len(a)
}

// ScoreDialogRE is the standard DialogRE scoring over the given argument pairs.
func ScoreDialogRE(preds Preds, gold []DocPairs, minConf float64) M {
	sch := DialogRESchema()
	perRel := map[string]*relCount{}
	var counts []metrics.Counts
	var errs []any
	for _, dp := range gold {
		did := dp.ID
		ps := identityClosure(assertedAbove(CloseInverses(preds[did], sch), minConf))
		var c metrics.Counts
		for _, g := range dp.Pairs {
			got, want := pairRelations(ps, g), setOf(g.R)
			tp, np, ng := tally(perRel, got, want)
			c = metrics.Counts{c[0] + tp, c[1] + np, c[2] + ng}
			if !sameSet(got, want) && len(errs) < 60 {
				errs = append(errs, M{"doc": did, "x": g.X, "y": g.Y, "gold": sortedSet(want), "pred": sortedSet(got)})
			}
		}
		counts = append(counts, c)
	}
	out := PRFCounts(counts, 1000, 13)
	per := M{}
	for r, c := range perRel {
		per[r] = metrics.PRF(c[0], c[1], c[2])
	}
	out["per_relation"] = per
	out["errors_sample"] = errs
	return out
}

// sortedKeys lists a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
