// Taxonomies as files. SKOS is the standard that taxonomy tools share, and CSV opens in a spreadsheet. What is written
// can be read again.

package taxonomies

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	namespaceIRI = "urn:argus:taxonomy:"
	between      = " | " // stands between the other names of a subject in a CSV file
)

// columns are the columns of a CSV file.
var columns = []string{"id", "subject", "broader", "definition", "other names"}

// skos is a term of SKOS.
func skos(name string) rdf.Term { return rdf.I(rdf.SKOS + name) }

// Export writes a taxonomy as a file.
func (s *Service) Export(ctx context.Context, sc scope.Scope, id string, f pb.Format) (*pb.ExportTaxonomyResponse,
	error) {
	t, err := s.One(ctx, sc, id)
	if err != nil {
		return nil, err
	}
	name := strings.Join(textutil.Words(t.Name), "-")
	if name == "" {
		name = "taxonomy"
	}
	if f == pb.Format_FORMAT_CSV {
		out, err := asCSV(t)
		return &pb.ExportTaxonomyResponse{Content: out, FileName: name + ".csv", MediaType: "text/csv"}, err
	}
	return &pb.ExportTaxonomyResponse{Content: asSKOS(t), FileName: name + ".ttl", MediaType: "text/turtle"}, nil
}

// asCSV writes one line per subject.
func asCSV(t *pb.Taxonomy) (string, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	rows := [][]string{columns}
	for _, x := range t.Subjects {
		rows = append(rows, []string{x.Id, plain(x.Label), x.ParentId, plain(x.Definition),
			plain(strings.Join(x.OtherNames, between))})
	}
	err := w.WriteAll(rows)
	return b.String(), err
}

// formula are the characters that make a spreadsheet take a cell for a formula.
const formula = "=+-@"

// plain keeps a spreadsheet from running a text as a formula, with the mark that it knows for a text.
func plain(s string) string {
	if s != "" && strings.ContainsRune(formula, rune(s[0])) {
		return "'" + s
	}
	return s
}

// unplain takes that mark away.
func unplain(s string) string {
	if len(s) > 1 && s[0] == '\'' && strings.ContainsRune(formula, rune(s[1])) {
		return s[1:]
	}
	return s
}

// asSKOS writes a concept scheme.
func asSKOS(t *pb.Taxonomy) string {
	g := rdf.NewGraph()
	g.Bind("skos", rdf.SKOS)
	g.Bind("tax", namespaceIRI)
	kind, scheme := rdf.I(rdf.RDF+"type"), rdf.I(namespaceIRI+t.Id)
	g.Add(scheme, kind, skos("ConceptScheme"))
	g.Add(scheme, skos("prefLabel"), rdf.L(t.Name))
	if t.Purpose != "" {
		g.Add(scheme, skos("definition"), rdf.L(t.Purpose))
	}
	for _, x := range t.Subjects {
		c := rdf.I(namespaceIRI + x.Id)
		g.Add(c, kind, skos("Concept"))
		g.Add(c, skos("inScheme"), scheme)
		g.Add(c, skos("prefLabel"), rdf.L(x.Label))
		if x.Definition != "" {
			g.Add(c, skos("definition"), rdf.L(x.Definition))
		}
		for _, o := range x.OtherNames {
			g.Add(c, skos("altLabel"), rdf.L(o))
		}
		if x.ParentId == "" {
			g.Add(scheme, skos("hasTopConcept"), c)
			continue
		}
		g.Add(c, skos("broader"), rdf.I(namespaceIRI+x.ParentId))
	}
	return g.Turtle()
}

// line is a subject of a file.
type line struct {
	id, label, broader, definition string
	others                         []string
}

// read makes the steps that add the subjects of a file.
func read(content string, f pb.Format) ([]*pb.Step, error) {
	var lines []line
	var err error
	switch f {
	case pb.Format_FORMAT_CSV:
		lines, err = fromCSV(content)
	case pb.Format_FORMAT_SKOS:
		lines, err = fromSKOS(content)
	default:
		return nil, fault.Invalid("Say in which format the file is, SKOS or CSV")
	}
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fault.Invalid("The file has no subject")
	}
	return adding(lines)
}

// adding orders subjects so that each comes after the one above it. New subjects are known by their names while they
// are added, so where a name comes twice the steps use the id of the file in its place, and rename it after that.
// done is 1 for a line that is being added and 2 after that.
func adding(lines []line) ([]*pb.Step, error) {
	at, times := map[string]line{}, map[string]int{}
	for _, l := range lines {
		at[l.id] = l
		times[foldName(l.label)]++
	}
	key := func(l line) string {
		if times[foldName(l.label)] <= 1 {
			return l.label
		}
		name := l.label + " (" + l.id + ")"
		for times[foldName(name)] > 0 {
			name += "'"
		}
		return name
	}
	var adds, renames []*pb.Step
	done := map[string]int{}
	var add func(l line) error
	add = func(l line) error {
		switch done[l.id] {
		case 1:
			return fault.Invalid("%s is above itself", l.label)
		case 2:
			return nil
		}
		done[l.id] = 1
		x := &pb.AddSubject{Label: key(l), Definition: l.definition, OtherNames: l.others}
		if l.broader != "" {
			up, ok := at[l.broader]
			if !ok {
				return fault.Invalid("%s is under %s, which the file does not have", l.label, l.broader)
			}
			if err := add(up); err != nil {
				return err
			}
			x.ParentId = newPrefix + key(up)
		}
		adds = append(adds, &pb.Step{Step: &pb.Step_Add{Add: x}})
		if key(l) != l.label {
			renames = append(renames, &pb.Step{Step: &pb.Step_Edit{Edit: &pb.EditSubject{Id: newPrefix + key(l),
				Label: &l.label}}})
		}
		done[l.id] = 2
		return nil
	}
	for _, l := range lines {
		if err := add(l); err != nil {
			return nil, err
		}
	}
	return append(adds, renames...), nil
}

// fromCSV reads a CSV file. It needs the columns subject and broader. broader is the id of a line, or its subject when
// the file has no ids.
func fromCSV(content string) ([]line, error) {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(content, "\ufeff")))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	head, err := r.Read()
	if err != nil {
		return nil, fault.Invalid("The file has no line with the names of the columns")
	}
	for i := range head {
		head[i] = strings.ToLower(strings.TrimSpace(head[i]))
	}
	if !slices.Contains(head, "subject") {
		return nil, fault.Invalid("The file needs a column called subject, and one called broader for the subject " +
			"above")
	}
	var out []line
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fault.Invalid("The file cannot be read: %s", err.Error())
		}
		get := func(col string) string {
			if i := slices.Index(head, col); i >= 0 && i < len(row) {
				return unplain(strings.TrimSpace(row[i]))
			}
			return ""
		}
		l := line{id: get("id"), label: get("subject"), broader: get("broader"), definition: get("definition")}
		if l.label == "" {
			continue
		}
		if l.id == "" {
			l.id = l.label
		}
		for o := range strings.SplitSeq(get("other names"), strings.TrimSpace(between)) {
			l.others = append(l.others, o)
		}
		out = append(out, l)
	}
}

// fromSKOS reads the concepts of a Turtle file. One with several broader ones goes under the first.
func fromSKOS(content string) ([]line, error) {
	g, err := rdf.ReadTurtle(content, namespaceIRI)
	if err != nil {
		return nil, fault.Invalid("The file cannot be read: %s", err.Error())
	}
	first := func(s rdf.Term, name string) string {
		v, ok := g.Value(s, skos(name))
		if !ok {
			return ""
		}
		return strings.TrimSpace(v.Value)
	}
	var out []line
	for _, c := range g.Subjects(rdf.I(rdf.RDF+"type"), skos("Concept")) {
		l := line{id: c.Value, label: first(c, "prefLabel"), broader: first(c, "broader"),
			definition: first(c, "definition")}
		if l.broader == "" {
			if up := g.Subjects(skos("narrower"), c); len(up) > 0 {
				l.broader = up[0].Value
			}
		}
		if l.label == "" {
			continue
		}
		for _, o := range g.Objects(c, skos("altLabel")) {
			l.others = append(l.others, o.Value)
		}
		out = append(out, l)
	}
	return out, nil
}
