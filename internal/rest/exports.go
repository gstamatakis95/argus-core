// The lists of the workbench as files: the glossary, the entities and the facts as CSV, JSON lines or Markdown.

package rest

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/loose"
)

// exportList answers GET /ui/team/export/{what}.
func (g *API) exportList(c *call) (any, error) {
	what, format := c.path("what"), c.q("format", "csv")
	switch what {
	case "glossary":
		terms, err := g.glossaryTerms(c)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return g.glossaryMarkdown(c, terms)
		}
		return export(c, what, format, glossaryRows(terms))
	case "entities":
		rows, err := g.entityExport(c)
		if err != nil {
			return nil, err
		}
		return export(c, what, format, rows)
	case "facts":
		rows, err := g.factExport(c)
		if err != nil {
			return nil, err
		}
		return export(c, what, format, rows)
	}
	return nil, status(http.StatusNotFound, "not found: '%s'", what)
}

// export writes rows as a file. The fields of a row are its columns, named by their JSON tags.
func export[T any](c *call, what, format string, rows []T) (any, error) {
	switch format {
	case "jsonl":
		body, err := jsonLines(rows)
		return download(c, body, "application/x-ndjson", what+".jsonl"), err
	case "csv":
		body, err := csvTable(rows)
		return download(c, body, "text/csv", what+".csv"), err
	}
	msg := "format is csv, jsonl"
	if what == "glossary" {
		msg += " or md"
	}
	return nil, status(http.StatusBadRequest, "%s", msg)
}

// download is a file answer.
func download(c *call, body, media, name string) *Raw {
	c.w.Header().Set("content-disposition", `attachment; filename="`+name+`"`)
	return &Raw{Media: media, Body: body}
}

// csvTable writes rows as CSV under a header of their JSON names.
func csvTable[T any](rows []T) (string, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	columns := reflect.TypeFor[T]()
	record := make([]string, columns.NumField())
	for i := range record {
		record[i] = columns.Field(i).Tag.Get("json")
	}
	_ = w.Write(record)
	for _, r := range rows {
		v := reflect.ValueOf(r)
		for i := range record {
			record[i] = csvCell(v.Field(i).Interface())
		}
		_ = w.Write(record)
	}
	w.Flush()
	return buf.String(), w.Error()
}

// csvCell is a value as a spreadsheet reads it. A decimal number keeps its point.
func csvCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s
	}
	return loose.Show(v)
}

// jsonLines writes one JSON object per row.
func jsonLines[T any](rows []T) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

// termRow is one row of the glossary file.
type termRow struct {
	Term       string `json:"term"`
	Kind       string `json:"kind"`
	Context    string `json:"context"`
	Definition string `json:"definition"`
	AlsoCalled string `json:"also_called"`
	Owner      string `json:"owner"`
	Review     string `json:"review"`
	Uses       int    `json:"uses"`
	ID         string `json:"id"`
}

// glossaryRows are the glossary terms as rows.
func glossaryRows(terms []*term) []termRow {
	rows := make([]termRow, len(terms))
	for i, t := range terms {
		rows[i] = termRow{Term: t.Label, Kind: t.Kind, Context: t.Context, Definition: t.Definition,
			AlsoCalled: strings.Join(t.Aliases, " | "), Owner: string(t.Owner),
			Review: t.Review, Uses: t.Uses, ID: t.ID}
	}
	return rows
}

// glossaryMarkdown is the glossary as a Markdown document.
func (g *API) glossaryMarkdown(c *call, terms []*term) (any, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Glossary\n\nOntology version %s, %d terms.\n", o.VersionString(), len(terms))
	for _, t := range terms {
		fmt.Fprintf(&sb, "\n## %s\n\n*%s, %s*\n\n%s\n", t.Label, t.Kind, t.Context,
			cmp.Or(t.Definition, "_No definition yet._"))
		if len(t.Aliases) > 0 {
			fmt.Fprintf(&sb, "\nAlso called: %s\n", strings.Join(t.Aliases, ", "))
		}
		if t.Owner != "" {
			fmt.Fprintf(&sb, "\nOwner: %s\n", string(t.Owner))
		}
	}
	return download(c, sb.String(), "text/markdown", "glossary.md"), nil
}

// everything is a page that holds a whole list.
const everything = math.MaxInt32

// entityRow is one row of the entity file.
type entityRow struct {
	Name            string `json:"name"`
	Class           string `json:"class"`
	AlsoCalled      string `json:"also_called"`
	Review          string `json:"review"`
	Facts           int    `json:"facts"`
	Sources         int    `json:"sources"`
	Assignee        string `json:"assignee"`
	OpenDiscussions int    `json:"open_discussions"`
	Origin          string `json:"origin"`
	ID              string `json:"id"`
}

// entityExport are the filtered entity list as rows.
func (g *API) entityExport(c *call) ([]entityRow, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	found, err := w.entities(entityQuery{q: c.q("q", ""), classID: c.q("class_id", ""), review: c.q("review", ""),
		sort: cmp.Or(c.q("sort", ""), "name"), limit: everything})
	if err != nil {
		return nil, err
	}
	marks, err := g.marksOf(c)
	if err != nil {
		return nil, err
	}
	rows := make([]entityRow, len(found.Items))
	for i, e := range found.Items {
		m := cmp.Or(marks[e.ID], &mark{})
		rows[i] = entityRow{Name: e.Name, Class: string(e.Class), AlsoCalled: strings.Join(e.Aliases, " | "),
			Review: e.Review, Facts: e.Facts, Sources: e.Documents, Assignee: m.Assignee, OpenDiscussions: m.Open,
			Origin: string(e.Origin), ID: e.ID}
	}
	return rows, nil
}

// factRow is one row of the fact file, with the first quote that says the fact.
type factRow struct {
	Subject      string  `json:"subject"`
	SubjectClass string  `json:"subject_class"`
	Property     string  `json:"property"`
	Object       string  `json:"object"`
	Value        any     `json:"value"`
	Statement    string  `json:"statement"`
	Confidence   float64 `json:"confidence"`
	Review       string  `json:"review"`
	State        string  `json:"state"`
	Origin       string  `json:"origin"`
	ValidFrom    string  `json:"valid_from"`
	Sources      int     `json:"sources"`
	Quote        string  `json:"quote"`
	Source       string  `json:"source"`
	Assignee     string  `json:"assignee"`
	ID           string  `json:"id"`
}

// factExport is the filtered fact list as rows.
func (g *API) factExport(c *call) ([]factRow, error) {
	q, err := factQueryOf(c)
	if err != nil {
		return nil, err
	}
	q.offset, q.limit = 0, everything
	if q.flagged != nil && !*q.flagged {
		q.flagged = nil
	}
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	found, err := w.facts(q)
	if err != nil {
		return nil, err
	}
	marks, err := g.marksOf(c)
	if err != nil {
		return nil, err
	}
	rows := make([]factRow, len(found.Items))
	for i, f := range found.Items {
		rows[i] = factRowOf(f, cmp.Or(marks[f.ID], &mark{}))
	}
	return rows, nil
}

// factRowOf is one fact as a row.
func factRowOf(f listedFact, m *mark) factRow {
	r := factRow{Subject: f.SubjectName(), Property: f.Property.Label, Object: f.ObjectName(), Value: f.Value,
		Statement: f.AssertionStatus, Confidence: f.Confidence, Review: f.Review, State: f.State,
		Origin: string(f.Origin), ValidFrom: string(f.ValidFrom), Sources: f.EvidenceCount, Assignee: m.Assignee,
		ID: f.ID}
	if f.Subject != nil {
		r.SubjectClass = string(f.Subject.Class)
	}
	if f.Object != nil {
		r.Value = ""
	}
	if len(f.Evidence) > 0 {
		r.Quote, r.Source = f.Evidence[0].Quote, f.Evidence[0].DocTitle
	}
	return r
}
