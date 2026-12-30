// The fields that documents carry as groups: the kind of source they came from, what the source says about itself, and
// the fields of a record. Any field works. Those with a few values that come again and again are proposed.

package clusters

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

const (
	// The names of fields start with where they are.
	ofSource = "source"
	ofMeta   = "meta:"
	ofRecord = "field:"

	fewNewest  = 400 // documents that are looked at to propose fields
	fewOldest  = 100
	mostFields = 60   // proposed
	leastShare = 0.05 // of the documents that have a proposed field
	mostLabel  = 120  // characters of a value
)

// ByField groups documents by the values of a field.
type ByField struct{ Docs docs.Reader }

// By is the field.
func (ByField) By() pb.By { return pb.By_BY_FIELD }

// Tree says what a field is called. Every value is a group.
func (ByField) Tree(_ context.Context, of string) (*Tree, error) {
	if of == ofSource {
		return &Tree{Name: "Kind of source"}, nil
	}
	for _, where := range []string{ofMeta, ofRecord} {
		if name, ok := strings.CutPrefix(of, where); ok && name != "" {
			return &Tree{Name: name}, nil
		}
	}
	return nil, fault.NotFound("there is no field %q. ListClusterSources names the fields", of)
}

// Changed reads the values of the documents that changed. A document store without a change feed is read again as a
// whole when it has another version.
func (b ByField) Changed(ctx context.Context, of, after string, limit int) ([]Labelled, string, bool, error) {
	q := documents.Query{Current: true, Body: strings.HasPrefix(of, ofRecord)}
	var next string
	more := false
	if b.Docs.Store.Capabilities().Feed {
		changes, err := b.Docs.Changes(ctx, after, limit)
		if err != nil || len(changes) == 0 {
			return nil, after, false, err
		}
		about := map[string]bool{}
		for _, c := range changes {
			about[c.DocID] = true
		}
		q.IDs, next, more = sortedKeys(about), changes[len(changes)-1].Cursor, true
	} else {
		version, err := b.Docs.Version(ctx)
		if err != nil || version == after {
			return nil, after, false, err
		}
		next = version
	}
	ds, err := b.Docs.List(ctx, q)
	if err != nil {
		return nil, "", false, err
	}
	out := make([]Labelled, len(ds))
	for i, d := range ds {
		out[i] = Labelled{Doc: d.ID, Label: valueOf(d, of)}
	}
	return out, next, more, nil
}

// valueOf is the value that a document has for a field, empty for none. Of several it is the first.
func valueOf(d documents.Document, of string) string {
	if of == ofSource {
		return d.SourceType
	}
	name, inMeta := strings.CutPrefix(of, ofMeta)
	name = strings.TrimPrefix(name, ofRecord)
	for _, f := range carried(d, inMeta) {
		if record.Key(f.Path) == name {
			return labelText(f.Value)
		}
	}
	return ""
}

// carried are the fields of a document: what its source says about it, or those of the record it is.
func carried(d documents.Document, inMeta bool) []record.Field {
	if inMeta {
		own := maps.Clone(d.Meta)
		delete(own, record.Meta)
		fields, err := record.FromMap(own)
		if err != nil {
			return nil
		}
		return fields
	}
	about, ok := record.Of(d.Meta)
	if !ok {
		return nil
	}
	var out []record.Field
	for _, f := range record.Read(d.Body, about) {
		out = append(out, f.Field)
	}
	return out
}

// labelText is a value on one line, cut when it is long.
func labelText(v string) string {
	v = strings.Join(strings.Fields(v), " ")
	if r := []rune(v); len(r) > mostLabel {
		return string(r[:mostLabel])
	}
	return v
}

// tried is a field in the documents that were looked at.
type tried struct {
	of, about string
	in        int
	values    map[string]int
	prose     bool
}

// Choices looks at some documents and proposes the fields that make sense as groups.
func (b ByField) Choices(ctx context.Context) ([]*pb.Choice, error) {
	some := map[string]documents.Document{}
	for order, n := range map[string]int{documents.Newest: fewNewest, documents.Oldest: fewOldest} {
		ds, err := b.Docs.List(ctx, documents.Query{Current: true, Order: order, Limit: n, Body: true})
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			some[d.ID] = d
		}
	}
	seen := map[string]*tried{}
	for _, d := range some {
		look(seen, d)
	}
	var out []*tried
	for _, t := range seen {
		if t.fits(len(some)) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b *tried) int {
		return cmp.Or(cmp.Compare(b.in, a.in), cmp.Compare(len(a.values), len(b.values)), cmp.Compare(a.of, b.of))
	})
	choices := make([]*pb.Choice, 0, len(out))
	for _, t := range out[:min(len(out), mostFields)] {
		tree, err := b.Tree(ctx, t.of)
		if err != nil {
			return nil, err
		}
		choices = append(choices, &pb.Choice{Of: t.of, Name: tree.Name, About: t.about,
			Groups: basic.Int32(len(t.values)),
			Share:  float64(t.in) / float64(len(some))})
	}
	return choices, nil
}

// look counts the values of all fields of a document.
func look(seen map[string]*tried, d documents.Document) {
	note(seen, ofSource, "Where it came from", d.SourceType)
	for _, inMeta := range []bool{true, false} {
		where, about, had := ofRecord, "Field of the record", map[string]bool{}
		if inMeta {
			where, about = ofMeta, "From the source"
		}
		for _, f := range carried(d, inMeta) {
			if key := record.Key(f.Path); !had[key] {
				had[key] = true
				note(seen, where+key, about, f.Value)
			}
		}
	}
}

// ours are the metadata that argus writes itself when a file is uploaded. They can be grouped by and are not proposed.
var ours = []string{"date_source", "upload."}

// note counts one value.
func note(seen map[string]*tried, of, about, value string) {
	v, isOurs := labelText(value), func(name string) bool { return strings.HasPrefix(of, ofMeta+name) }
	if v == "" || slices.ContainsFunc(ours, isOurs) {
		return
	}
	t := seen[of]
	if t == nil {
		t = &tried{of: of, about: about, values: map[string]int{}}
		seen[of] = t
	}
	t.in++
	t.values[v]++
	t.prose = t.prose || record.IsProse(value) || expr.IsDate(v)
}

// fits tells whether a field makes groups: enough documents have it, and its values come again.
func (t *tried) fits(all int) bool {
	n := len(t.values)
	return !t.prose && n >= 2 && n <= mostTopics && t.in >= 2*n && float64(t.in) >= leastShare*float64(all)
}
