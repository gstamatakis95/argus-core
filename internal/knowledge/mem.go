// In-memory implementations of the ports: an ontology built in code, a review store and a document source. Tests
// use them, and so does a process that runs knowledge without the registry, review or ingest domains.

package knowledge

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// MemOntology is an ontology held in memory.
type MemOntology struct {
	mu      sync.RWMutex
	classes map[string]Class
	props   map[string]Property
	order   []string
	version string
}

// NewMemOntology makes an empty ontology at version 0.0.1.
func NewMemOntology() *MemOntology {
	return &MemOntology{classes: map[string]Class{}, props: map[string]Property{}, version: "0.0.1"}
}

// AddClass adds or replaces a class.
func (m *MemOntology) AddClass(c Class) *MemOntology {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.Status == "" {
		c.Status = "accepted"
	}
	m.classes[c.ID] = c
	return m
}

// AddProperty adds or replaces a property, cardinality defaults to many.
func (m *MemOntology) AddProperty(p Property) *MemOntology {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.Cardinality == "" {
		p.Cardinality = "many"
	}
	if p.Status == "" {
		p.Status = "accepted"
	}
	if _, ok := m.props[p.ID]; !ok {
		m.order = append(m.order, p.ID)
	}
	m.props[p.ID] = p
	return m
}

// SetKey declares the identifying property of a class.
func (m *MemOntology) SetKey(class, property string) *MemOntology {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.classes[class]
	c.Key = property
	m.classes[class] = c
	return m
}

// Ontology returns the ontology itself (it does not change with the point of view).
func (m *MemOntology) Ontology(context.Context) (Ontology, error) {
	return m, nil
}

// Class looks up a class.
func (m *MemOntology) Class(id string) (Class, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.classes[id]
	return c, ok
}

// Property looks up a property.
func (m *MemOntology) Property(id string) (Property, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.props[id]
	return p, ok
}

// Classes lists the ids of the classes in order.
func (m *MemOntology) Classes() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.classes))
}

// Properties lists the properties in the order they were added.
func (m *MemOntology) Properties() []Property {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Property, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.props[id])
	}
	return out
}

// Ancestors lists the parents of a class, nearest first.
func (m *MemOntology) Ancestors(id string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	seen := map[string]bool{id: true}
	cur, ok := m.classes[id]
	for ok && cur.Parent != "" && !seen[cur.Parent] {
		out = append(out, cur.Parent)
		seen[cur.Parent] = true
		cur, ok = m.classes[cur.Parent]
	}
	return out
}

// Descendants lists every class below one, among the accepted classes.
func (m *MemOntology) Descendants(id string) []string {
	m.mu.RLock()
	ids := slices.Sorted(maps.Keys(m.classes))
	classes := maps.Clone(m.classes)
	m.mu.RUnlock()
	var out []string
	stack := []string{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range ids {
			if classes[c].Parent == cur && classes[c].Status != "deprecated" && !slices.Contains(out, c) {
				out = append(out, c)
				stack = append(stack, c)
			}
		}
	}
	return out
}

// IsA tells whether a class is the ancestor or one of its descendants.
func (m *MemOntology) IsA(class, ancestor string) bool {
	return class != "" && ancestor != "" && (class == ancestor || slices.Contains(m.Ancestors(class), ancestor))
}

// Version is the ontology version.
func (m *MemOntology) Version() string {
	return m.version
}

// MemReview keeps review items, tags and rules in memory.
type MemReview struct {
	mu    sync.Mutex
	items []Item
	tags  map[string]string
	rules []memRule
}

type memRule struct {
	Rule
	active bool
}

// NewMemReview makes an empty review store.
func NewMemReview() *MemReview {
	return &MemReview{tags: map[string]string{}}
}

// AddItem stores an item as open.
func (m *MemReview) AddItem(_ context.Context, it Item) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it.ID == "" {
		it.ID = textutil.NewID("rev")
	}
	if it.Status == "" {
		it.Status = "open"
	}
	m.items = append(m.items, it)
	return it.ID, nil
}

// Items lists the items of a kind (every kind when empty), oldest first.
func (m *MemReview) Items(_ context.Context, kind string) ([]Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Item
	for _, it := range m.items {
		if kind == "" || it.Kind == kind {
			out = append(out, it)
		}
	}
	return out, nil
}

// SupersedeOpen marks the open items about a target as superseded.
func (m *MemReview) SupersedeOpen(_ context.Context, targetID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].TargetID == targetID && m.items[i].Status == "open" {
			m.items[i].Status = "superseded"
		}
	}
	return nil
}

// Tags returns the review tag of every tagged target.
func (m *MemReview) Tags(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.tags), nil
}

// SetTag tags a target.
func (m *MemReview) SetTag(_ context.Context, _, targetID, tag, _ string) error {
	if !slices.Contains(Tags, tag) {
		return fmt.Errorf("unknown review tag %q", tag)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tags[targetID] = tag
	return nil
}

// AddRule adds an active rule unless the same one is active already.
func (m *MemReview) AddRule(_ context.Context, kind string, payload map[string]any, _, _ string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm, _ := store.Normalize(payload).(map[string]any)
	for _, r := range m.rules {
		if r.active && r.Kind == kind && reflect.DeepEqual(r.Payload, norm) {
			return r.ID, nil
		}
	}
	r := memRule{Rule: Rule{ID: textutil.NewID("rul"), Kind: kind, Payload: norm}, active: true}
	m.rules = append(m.rules, r)
	return r.ID, nil
}

// ActiveRules lists the active rules of a kind, oldest first.
func (m *MemReview) ActiveRules(_ context.Context, kind string) ([]Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Rule
	for _, r := range m.rules {
		if r.active && (kind == "" || r.Kind == kind) {
			out = append(out, r.Rule)
		}
	}
	return out, nil
}

// DeactivateRule turns a rule off.
func (m *MemReview) DeactivateRule(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rules {
		if m.rules[i].ID == id {
			m.rules[i].active = false
		}
	}
	return nil
}

// PurgeQuotes drops the examples with a quote of purged documents and takes their words out of the items.
func (m *MemReview) PurgeQuotes(_ context.Context, docIDs, facts, quotes []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = slices.DeleteFunc(m.rules, func(r memRule) bool {
		return r.Kind == "fact_example" && slices.Contains(quotes, store.Str(r.Payload, "quote"))
	})
	for i, it := range m.items {
		if slices.Contains(docIDs, store.Str(it.Payload, "doc_id")) || RaisedBy(it.Payload, facts) {
			m.items[i].Payload = Unquoted(it.Payload)
		}
	}
	return nil
}

// MemDocs is a document source held in memory.
type MemDocs struct {
	mu   sync.RWMutex
	docs map[string]Document
}

// NewMemDocs makes an empty document source.
func NewMemDocs() *MemDocs {
	return &MemDocs{docs: map[string]Document{}}
}

// Put adds or replaces a document.
func (m *MemDocs) Put(d Document) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.docs[d.ID] = d
}

// Documents returns the known documents among ids.
func (m *MemDocs) Documents(_ context.Context, ids []string) (map[string]Document, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]Document{}
	for _, id := range ids {
		if d, ok := m.docs[id]; ok {
			out[id] = d
		}
	}
	return out, nil
}

// sortedStrings returns the keys of a set in order.
func sortedStrings(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
