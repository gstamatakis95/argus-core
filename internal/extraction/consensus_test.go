// Consensus over independent readings (tests/test_consensus.py): alignment by shared pairs, majority vote,
// pooled label and direction, a subclass kept against a synonym, a stated class kept on one reading.

package extraction

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// tcls is a test class of one reading.
func tcls(label string, inst []string, members []string, stated bool) *cluster {
	if members == nil {
		members = []string{label}
	}
	c := &cluster{key: label, members: members, head: label, label: label, aliases: []string{}, inst: basic.SetOf(inst),
		docs: basic.SetOf([]string{"d1", "d2"}), stated: stated}
	if stated {
		c.definition = label + " def"
	}
	return c
}

// tprop is a test property of one reading.
func tprop(label, domain, rng string, pairs []pair, forms map[string]map[string]float64) *prop {
	p := &prop{kind: "object", label: label, flip: map[string]bool{}, labels: map[string]string{},
		pairs: map[pair]strset{}, docs: basic.SetOf([]string{"d1", "d2"}), sigS: newCounter[string](),
		sigO: newCounter[string](), dtypes: newCounter[string](), forms: map[string]*counter[string]{},
		domain: domain, rng: rng, cardinality: "many", aliases: []string{}}
	for _, m := range basic.SortedKeys(forms) {
		p.members = append(p.members, m)
		p.flip[m], p.labels[m] = false, label
		c := newCounter[string]()
		for _, w := range basic.SortedKeys(forms[m]) {
			c.add(w, forms[m][w])
		}
		p.forms[m] = c
	}
	for _, pr := range pairs {
		p.addPair(pr, strset{"d1": true})
	}
	p.sigS.add(domain, float64(len(pairs)))
	p.sigO.add(rng, float64(len(pairs)))
	p.dtypes.add("string", float64(len(pairs)))
	return p
}

var tpairs = []pair{{"acme", "t1"}, {"acme", "t2"}, {"bolt", "t3"}, {"core", "t4"}}

// reading is one test reading of the corpus.
func reading(word string, nWord float64, other string, nOther float64, reverse bool, extra *prop,
	split bool) *Discovery {
	d := &Discovery{cl: map[string]*cluster{}, parent: map[string]string{}, surface: map[string]*counter[string]{}}
	d.cl["account"] = tcls("account", []string{"acme", "bolt", "core"}, nil, false)
	d.cl["ticket"] = tcls("ticket", []string{"t1", "t2", "t3", "t4"}, nil, false)
	var im []string
	if !split {
		im = []string{"issue", "outage"}
	}
	d.cl["issue"] = tcls("issue", []string{"i1", "i2"}, im, false)
	if split {
		d.cl["outage"] = tcls("outage", []string{"o1", "o2"}, nil, false)
		d.parent["outage"] = "issue"
	}
	if reverse {
		var rp []pair
		for _, p := range tpairs {
			rp = append(rp, pair{p[1], p[0]})
		}
		d.props = []*prop{tprop("opened by", "ticket", "account", rp,
			map[string]map[string]float64{"open by#ticket>account": {"opened by": 6}})}
	} else {
		d.props = []*prop{tprop(word, "account", "ticket", tpairs, map[string]map[string]float64{
			word + "#account>ticket": {word: nWord}, other + "#account>ticket": {other: nOther}})}
	}
	if extra != nil {
		d.props = append(d.props, extra)
	}
	d.clOrder = basic.SortedKeys(d.cl)
	return d
}

// TestMajorityAlignmentLabelAndDirection aligns three wordings in two directions into one property.
func TestMajorityAlignmentLabelAndDirection(t *testing.T) {
	junk := tprop("is a", "account", "ticket", []pair{{"acme", "x1"}, {"bolt", "x2"}, {"core", "x3"}},
		map[string]map[string]float64{"a#account>ticket": {"is a": 3}})
	views := []*Discovery{reading("opened", 9, "raised", 6, false, nil, true),
		reading("raised", 8, "opened", 7, false, junk, true), reading("opened", 5, "raised", 5, true, nil, true)}
	m := mergeViews(views, 0)
	if len(m.props) != 1 {
		t.Fatalf("want one property, got %d", len(m.props))
	}
	p := m.props[0]
	if p.domain != "account" || p.label != "opened" || p.rng != "ticket" || p.readings != 3 {
		t.Fatalf("got %s %s %s %d", p.domain, p.label, p.rng, p.readings)
	}
	if !slices.Contains(p.aliases, "~opened by") || !slices.Contains(p.aliases, "raised") {
		t.Fatalf("aliases %v", p.aliases)
	}
	found := false
	for _, d := range m.report["properties_dropped"].([]any) {
		l, _ := d.(map[string]any)["labels"].([]string)
		found = found || slices.Equal(l, []string{"is a"})
	}
	if !found {
		t.Fatalf("junk not dropped: %v", m.report["properties_dropped"])
	}
}

// TestSubclassBeatsSynonymAndStatedClassNeedsOneReading keeps a distinction one reading makes and a class the
// sources define.
func TestSubclassBeatsSynonymAndStatedClassNeedsOneReading(t *testing.T) {
	views := []*Discovery{reading("opened", 9, "raised", 1, false, nil, true),
		reading("opened", 9, "raised", 1, false, nil, false), reading("opened", 9, "raised", 1, false, nil, false)}
	views[2].cl["party"] = tcls("party", nil, nil, true)
	views[2].clOrder = basic.SortedKeys(views[2].cl)
	m := mergeViews(views, 0)
	if m.parent["outage"] != "issue" {
		t.Fatalf("outage parent %q", m.parent["outage"])
	}
	if c := m.cl["party"]; c == nil || c.readings != 1 {
		t.Fatalf("party %v", c)
	}
	o := SchemaOfViews(views, DefaultParams())
	byLabel := map[string]string{}
	for _, c := range o.ActiveClasses() {
		byLabel[c.Label] = c.ID
	}
	for _, l := range []string{"account", "ticket", "issue", "outage", "party"} {
		if byLabel[l] == "" {
			t.Fatalf("class %s missing: %v", l, byLabel)
		}
	}
	if c := o.Classes[byLabel["outage"]]; c.Parent == nil || *c.Parent != byLabel["issue"] {
		t.Fatal("outage is not under issue")
	}
	ok := false
	for _, p := range o.ActiveProperties("object") {
		ok = ok || (knowledge.PredKey(p.Label) == "open" && p.Domain == byLabel["account"] &&
			p.Range == byLabel["ticket"])
	}
	if !ok {
		t.Fatal("no account open ticket property")
	}
}

// TestCovering takes the common parent of most observations, however a stray one is typed.
func TestCovering(t *testing.T) {
	parent := map[string]string{"outage": "issue", "bug": "issue", "request": "issue"}
	chain := func(c string) []string {
		if parent[c] == "" {
			return []string{c}
		}
		return []string{c, parent[c]}
	}
	for _, c := range []struct {
		seen []string
		n    []float64
		want string
	}{
		{[]string{"outage", "bug", "request", "integration"}, []float64{10, 5, 4, 4}, "issue"},
		{[]string{"outage", "issue"}, []float64{4, 0}, "outage"},
		{[]string{"plan", "account"}, []float64{3, 2}, "plan"},
	} {
		counts := newCounter[string]()
		for i, x := range c.seen {
			counts.add(x, c.n[i])
		}
		if got := covering(c.seen, counts, chain); got != c.want {
			t.Errorf("%v: %q, want %q", c.seen, got, c.want)
		}
	}
}

// TestLinkNamedColumn makes a relation of a column that holds the names of a class, and leaves plain text alone.
func TestLinkNamedColumn(t *testing.T) {
	column := func(label string, values ...string) *prop {
		p := tprop(label, "agent", "", nil, map[string]map[string]float64{label + "#agent": {label: 6}})
		p.kind = "data"
		for i, v := range values {
			p.addPair(pair{[]string{"ann", "bob", "cid"}[i], v}, strset{"d1": true})
		}
		p.sigS.add("agent", 3)
		p.dtypes.add("string", 3)
		return p
	}
	view := func() *Discovery {
		return &Discovery{surface: map[string]*counter[string]{}, parent: map[string]string{},
			cl: map[string]*cluster{"agent": tcls("agent", []string{"ann", "bob", "cid"}, nil, false),
				"office": tcls("office", []string{"porto", "graz", "leeds"}, nil, false)},
			props: []*prop{column("office", "Porto", "Graz", "Porto"), column("shift", "early", "late", "early")}}
	}
	got := map[string]string{}
	for _, p := range mergeViews([]*Discovery{view(), view(), view()}, 0).props {
		got[p.label] = p.kind + " " + p.rng
	}
	if got["office"] != "object office" || got["shift"] != "data " {
		t.Errorf("got %q", got)
	}
}

// TestSignatureClass keeps the common kind beside a vaguer word for it, and takes the shared parent beside other kinds.
func TestSignatureClass(t *testing.T) {
	m := &merger{parent: map[string]string{"home policy": "policy", "auto policy": "policy"}}
	for _, c := range []struct {
		other string
		want  string
	}{{"policy", "home policy"}, {"auto policy", "policy"}} {
		counts := newCounter[string]()
		counts.add("home policy", 65)
		counts.add(c.other, 35)
		if got := m.lca(counts, true); got != c.want {
			t.Errorf("beside %s: %q, want %q", c.other, got, c.want)
		}
	}
}

// TestSignatureOfAFamily takes the shared parent when a fair part is kin of the common kind, and keeps the common kind
// beside as many strangers, a single slip, or kinds of its own. An attribute stays with the common kind.
func TestSignatureOfAFamily(t *testing.T) {
	m := &merger{parent: map[string]string{"outage": "issue", "bug": "issue", "request": "issue",
		"data loss": "outage"}}
	for want, cases := range map[string][]map[string]float64{
		"issue": {{"outage": 12, "issue": 3, "request": 2, "bug": 1}},
		"outage": {{"outage": 12, "issue": 3, "team": 3}, {"outage": 12, "issue": 3, "bug": 1},
			{"outage": 12, "issue": 1, "data loss": 5}},
	} {
		for _, c := range cases {
			counts := newCounter[string]()
			for _, k := range slices.Sorted(maps.Keys(c)) {
				counts.add(k, c[k])
			}
			if got := m.lca(counts, true); got != want {
				t.Errorf("%v: %q, want %q", c, got, want)
			}
			if got := m.lca(counts, false); got != "outage" {
				t.Errorf("an attribute of %v went to %q", c, got)
			}
		}
	}
}

// TestWiderEnd takes the class above when several pairs end at things that only it has, and not for one slip, for
// pairs of a single reading or for things that another reading puts into the narrower class.
func TestWiderEnd(t *testing.T) {
	m := &merger{parent: map[string]string{"integration": "feature"}, cl: map[string]*cluster{
		"integration": {inst: strset{"jira": true, "slack": true}},
		"feature":     {inst: strset{"routing": true, "jira": true}}}}
	for _, c := range []struct {
		ends []string
		by   map[int]bool
		want string
	}{{[]string{"jira", "slack", "routing", "routing"}, map[int]bool{0: true, 1: true}, "feature"},
		{[]string{"jira", "slack", "routing", "routing"}, map[int]bool{0: true}, "integration"},
		{[]string{"jira", "slack", "routing"}, map[int]bool{0: true, 1: true}, "integration"},
		{[]string{"jira", "jira", "slack"}, map[int]bool{0: true, 1: true}, "integration"}} {
		said := map[pair]map[int]bool{}
		for i, x := range c.ends {
			said[pair{fmt.Sprint("incident ", i), x}] = c.by
		}
		if got := m.wider("integration", said, 1); got != c.want {
			t.Errorf("%v: %q, want %q", c.ends, got, c.want)
		}
	}
	if got := m.wider("", nil, 0); got != "" {
		t.Errorf("without a class: %q", got)
	}
}

// TestFoldKeepsAKind folds a vague class into the parent of the roles that cover it, unless its definition says that it
// is a kind of that parent.
func TestFoldKeepsAKind(t *testing.T) {
	for definition, kept := range map[string]bool{"Somebody we talk to.": false, "A person that we talk to.": true} {
		all := strset{"ann": true, "bob": true, "eve": true, "joe": true}
		m := &merger{report: map[string]any{}, parent: map[string]string{"agent": "person", "customer": "person"},
			cl: map[string]*cluster{
				"person":   {label: "person", inst: strset{}, docs: strset{}},
				"agent":    {label: "agent", inst: strset{"ann": true, "bob": true}, docs: strset{}},
				"customer": {label: "customer", inst: strset{"eve": true, "joe": true}, docs: strset{}},
				"contact":  {label: "contact", inst: all, docs: strset{}, definition: definition}}}
		m.foldGeneric()
		if (m.cl["contact"] != nil) != kept {
			t.Errorf("%q: kept %v, want %v", definition, !kept, kept)
		}
	}
}

// TestRatherName does not make another name of a class out of the name of a thing.
func TestRatherName(t *testing.T) {
	word := func(n float64) *typeObs {
		o := &typeObs{labels: newCounter[string]()}
		o.labels.add("w", n)
		return o
	}
	d := &Discovery{types: map[string]*typeObs{"integration": word(9), "slackline": word(1), "connector": word(4)},
		surface: map[string]*counter[string]{}}
	d.surf("slackline").add("Slackline", 17)
	d.surf("connector").add("Connector", 2)
	c := &cluster{head: "integration"}
	d.nameCluster(c, []string{"connector", "integration", "slackline"})
	if len(c.aliases) != 1 || c.aliases[0] != "w" || d.ratherName("connector") || !d.ratherName("slackline") {
		t.Errorf("aliases %v", c.aliases)
	}
}
