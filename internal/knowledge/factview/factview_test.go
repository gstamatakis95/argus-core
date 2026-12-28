// What a fact looks like in an answer: its ends follow merges, and unknown parts read as null.

package factview

import (
	"encoding/json"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// words knows one class and one property.
type words struct{}

// Class returns the class "c".
func (words) Class(id string) (knowledge.Class, bool) {
	return knowledge.Class{ID: id, Label: "Customer"}, id == "c"
}

// Property returns the property "p".
func (words) Property(id string) (knowledge.Property, bool) {
	return knowledge.Property{ID: id, Label: "uses", Kind: "relation", Range: "c", Cardinality: "many"}, id == "p"
}

// graph holds Acme, its merged spelling, and a tag on one fact.
func graph() *Graph {
	return &Graph{Words: words{}, Tags: map[string]string{"f1": "ACCEPTED"}, Entities: map[string]store.Row{
		"acme": {"id": "acme", "name": "Acme", "class_id": "c", "status": "active"},
		"acne": {"id": "acne", "name": "Acne", "class_id": "c", "status": "merged", "merged_into": "acme"}}}
}

// TestAFactFollowsMerges shows a fact about a merged entity under the entity that stands for it now.
func TestAFactFollowsMerges(t *testing.T) {
	f := graph().Fact(store.Row{"id": "f1", "subject_id": "acne", "object_id": "acme", "property_id": "p",
		"status": "committed", "confidence": 0.8})
	if f.SubjectName() != "Acme" || f.ObjectID() != "acme" || f.Subject.Class != "Customer" || f.Says() != "Acme" {
		t.Errorf("ends: %+v %+v", f.Subject, f.Object)
	}
	if f.Property.Label != "uses" || f.Review != "ACCEPTED" || !f.Live() {
		t.Errorf("fact: %+v", f)
	}
	if !f.TouchesClass(nil) || !f.TouchesClass(map[string]bool{"c": true}) ||
		f.TouchesClass(map[string]bool{"d": true}) {
		t.Error("the classes a fact touches are wrong")
	}
}

// TestUnknownPartsReadAsNull shows a fact with a value whose subject is gone and whose property nobody knows.
func TestUnknownPartsReadAsNull(t *testing.T) {
	f := graph().Fact(store.Row{"id": "f2", "subject_id": "gone", "property_id": "x", "value_norm": "10",
		"status": "rejected"})
	if f.SubjectName() != "" || f.ObjectName() != "" || f.Says() != "10" || f.Review != "REJECTED" || f.Live() {
		t.Errorf("fact: %+v", f)
	}
	b, err := json.Marshal(f.Cite(nil))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"subject", "object", "speaker", "valid_to"} {
		if v, ok := m[part]; !ok || v != nil {
			t.Errorf("%s: %s", part, b)
		}
	}
	if e, ok := m["evidence"].([]any); !ok || len(e) != 0 || m["evidence_count"] != 0.0 {
		t.Errorf("evidence: %s", b)
	}
}

// TestAListShowsSomeEvidence cuts the passages of a list and counts all of them.
func TestAListShowsSomeEvidence(t *testing.T) {
	all := make([]Evidence, 6)
	c, whole := Fact{}.Cite(all), Fact{}.CiteAll(all)
	if len(c.Evidence) != maxShown || c.EvidenceCount != 6 || len(whole.Evidence) != 6 {
		t.Errorf("shown %d and %d of %d", len(c.Evidence), len(whole.Evidence), c.EvidenceCount)
	}
}

// TestValueKeepsTheWordsOfTheSource shows a value as written when only its case was changed to compare it.
func TestValueKeepsTheWordsOfTheSource(t *testing.T) {
	for _, c := range []struct{ value, norm, want any }{
		{"Sept. 3", "sept. 3", "Sept. 3"},
		{"3 April 2026", "2026-04-03", "2026-04-03"},
		{"soon", nil, "soon"},
		{nil, "310", "310"},
	} {
		if got := Value(map[string]any{"value": c.value, "value_norm": c.norm}); got != c.want {
			t.Errorf("%v and %v read as %v", c.value, c.norm, got)
		}
	}
}

// TestSourceDay tells a start that is only the day of the source from one that the source or a person gave.
func TestSourceDay(t *testing.T) {
	for name, c := range map[string]struct {
		row  store.Row
		want bool
	}{
		"said on a day": {store.Row{"valid_from": "2026-06-10"}, true},
		"no day":        {store.Row{}, false},
		"stated": {store.Row{"valid_from": "2026-06-10",
			"features": map[string]any{"temporal": map[string]any{"rule": "backend"}}}, false},
		"set by a person": {store.Row{"valid_from": "2026-06-10", "locked": true}, false},
	} {
		if got := graph().Fact(c.row).SourceDay; got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
