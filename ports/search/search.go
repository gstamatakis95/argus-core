// Package search is the port for a search index. Core projects its rows into documents, keeps an index current with
// the version log and asks it to rank candidates. What stores the documents is behind Index: memory in core,
// OpenSearch on the platform. An index never decides who may see a document: every call names the scope, and an
// adapter must confine reads, writes and counts to it.
package search

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// Scope is the tenant and namespace a call works in.
type Scope = scope.Scope

// Kinds are the kinds of documents, in build order.
var Kinds = []string{"entities", "facts", "documents", "chunks", "schema"}

// DocumentKinds are the kinds the document layer fills, KnowledgeKinds those of the knowledge layer above it.
var (
	DocumentKinds  = []string{"documents", "chunks"}
	KnowledgeKinds = []string{"entities", "facts", "schema"}
)

// The layers that keep a State of their own in a shared index.
const (
	DocumentLayer  = "documents"
	KnowledgeLayer = "knowledge"
)

// Format is raised when a new version puts something else into the documents or indexes them in another way. An index
// that outlives a process keeps the documents of each format apart. So the first start of the new version builds its
// own, and the one before still finds its documents.
const Format = 1

// HasVector tells whether documents of a kind carry a vector.
func HasVector(kind string) bool {
	return kind == "entities" || kind == "facts" || kind == "chunks" || kind == "schema"
}

// Query is one ranking request against one kind. A candidate must be live (an active entity, a live fact, an active
// schema element, a passage or document that is not superseded), match every filter, hold at When,
// be one of IDs when they are given, and touch Near when it is given: an entity in it, or a fact with an end in it.
// Vectors asks for the documents' vectors with them. An index may leave them out otherwise.
type Query struct {
	Kind    string
	Text    string
	Vec     []float32
	Size    int
	Filters map[string]any
	When    When
	IDs     map[string]bool
	Near    map[string]bool
	Methods []string
	Vectors bool
}

// Wants tells whether a method ("bm25" or "vector") is asked for. Every method is when none is named.
func (q Query) Wants(method string) bool {
	if slices.Contains(q.Methods, method) {
		return true
	}
	return len(q.Methods) == 0
}

// Ranked is what an index returns: the ids per list ("lexical", "vector") in rank order, their scores, the
// documents named, and the order the lists were made in. Vector scores are cosines.
type Ranked struct {
	Lists  map[string][]string
	Scores map[string]map[string]float64
	Docs   map[string]Doc
	Order  []string
}

// Index stores and ranks documents. A write is visible to the next Rank of any process.
type Index interface {
	Name() string
	Put(ctx context.Context, s Scope, kind string, docs []Doc) error
	Remove(ctx context.Context, s Scope, kind string, ids []string) error
	Replace(ctx context.Context, s Scope, kind string, docs []Doc) error
	Rank(ctx context.Context, s Scope, q Query) (Ranked, error)
	Counts(ctx context.Context, s Scope) (map[string]int, error)
}

// State is where the documents of one layer stand in a scope: the newest version applied, the stamp of the ontology or
// of the sources they were built from, and the embedder of their vectors.
type State struct {
	Cursor   string `json:"cursor"`
	Sources  string `json:"sources"`
	Schema   string `json:"schema"`
	Embedder string `json:"embedder"`
	BuiltAt  string `json:"built_at"`
}

// Keeper is offered by an index that outlives a process and is shared by several: it keeps the State of each scope and
// layer next to the documents, so a new process goes on where another stopped and a lost index is rebuilt.
type Keeper interface {
	State(ctx context.Context, s Scope, layer string) (State, bool, error)
	Keep(ctx context.Context, s Scope, layer string, st State) error
}

// Doc is one projected document: the denormalised record of one entity, fact, passage, schema element or source,
// keyed by field name. Every document carries id, review tags, both time axes (valid_from, valid_to, tx_from, tx_to)
// and, for the kinds HasVector names, its vector.

// Doc is one projected document.
type Doc map[string]any

// Str reads a field as a string, nil and missing are empty.
func (d Doc) Str(k string) string {
	switch v := d[k].(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int, int64, bool:
		return fmt.Sprint(v)
	}
	return fmt.Sprint(d[k])
}

// Strings reads a list field of strings.
func (d Doc) Strings(k string) []string {
	switch v := d[k].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Bool reads a boolean field.
func (d Doc) Bool(k string) bool {
	b, _ := d[k].(bool)
	return b
}

// Vector reads the document's vector.
func (d Doc) Vector() []float32 {
	v, _ := d["vector"].([]float32)
	return v
}

// The time a search is about: a point or a period on each axis. Valid time is when a fact holds in the world,
// transaction time when the system believed it.

var isoRe = regexp.MustCompile(`^\d{4}(-\d{2}(-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?)?)?)?$`)

// MinT is the open lower bound of a range.
const MinT = "0001-01-01T00:00:00Z"

// ISO returns a value that is an ISO date or instant with T between date and time, else the empty string.
func ISO(v any) string {
	s, ok := v.(string)
	if !ok || !isoRe.MatchString(strings.TrimSpace(s)) {
		return ""
	}
	return strings.ReplaceAll(strings.TrimSpace(s), " ", "T")
}

// When is a point or a period on each time axis.
type When struct {
	ValidAt   string
	TxAt      string
	ValidFrom string
	ValidTo   string
	TxFrom    string
	TxTo      string
}

// Check refuses a bound that is not an ISO-8601 date or time.
func (w When) Check() error {
	for _, f := range [][2]string{{"valid_at", w.ValidAt}, {"tx_at", w.TxAt}, {"valid_from", w.ValidFrom},
		{"valid_to", w.ValidTo}, {"tx_from", w.TxFrom}, {"tx_to", w.TxTo}} {
		if f[1] != "" && ISO(f[1]) == "" {
			return fmt.Errorf("%s is not an ISO-8601 date or time: '%s'", f[0], f[1])
		}
	}
	return nil
}

// Norm refuses what Check refuses and dates that are not on the calendar, and writes every other bound the way stored
// times are written: a month or a year as its first day, an instant in UTC with microseconds, a midnight as its date.
// An index compares times as text, so it is given only bounds that went through here.
func (w When) Norm() (When, error) {
	if err := w.Check(); err != nil {
		return w, err
	}
	for name, at := range map[string]*string{"valid_at": &w.ValidAt, "tx_at": &w.TxAt, "valid_from": &w.ValidFrom,
		"valid_to": &w.ValidTo, "tx_from": &w.TxFrom, "tx_to": &w.TxTo} {
		if *at == "" {
			continue
		}
		n, err := bitemporal.NormTime(*at)
		if err != nil || !onCalendar(n) {
			return w, fmt.Errorf("%s is not a day of the calendar: '%s'", name, *at)
		}
		*at = bitemporal.Day(n)
	}
	return w, nil
}

// onCalendar tells whether a normalised time begins with a day of the years 1 to 9999.
func onCalendar(n string) bool {
	if len(n) < len(time.DateOnly) {
		return false
	}
	t, err := time.Parse(time.DateOnly, n[:len(time.DateOnly)])
	return err == nil && t.Year() >= 1
}

// Any tells whether any bound is set.
func (w When) Any() bool {
	return w != When{}
}

// Travels tells whether the question is about an earlier state of belief.
func (w When) Travels() bool {
	return w.TxAt != "" || w.TxFrom != "" || w.TxTo != ""
}

// Valid is the same time on the valid axis only.
func (w When) Valid() When {
	return When{ValidAt: w.ValidAt, ValidFrom: w.ValidFrom, ValidTo: w.ValidTo}
}

// Holds tests a projected document's intervals: a point must fall inside, a period must overlap. The bounds are those
// of Norm.
func (w When) Holds(d Doc) bool {
	axes := []struct{ axis, at, from, to string }{{"valid", w.ValidAt, w.ValidFrom, w.ValidTo},
		{"tx", w.TxAt, w.TxFrom, w.TxTo}}
	for _, a := range axes {
		lo, hi := bitemporal.Day(d.Str(a.axis+"_from")), bitemporal.Hi(bitemporal.Day(d.Str(a.axis+"_to")))
		if a.at != "" && (a.at < lo || a.at >= hi) {
			return false
		}
		if a.from != "" || a.to != "" {
			if lo >= bitemporal.Hi(a.to) || a.from >= hi {
				return false
			}
		}
	}
	return true
}
