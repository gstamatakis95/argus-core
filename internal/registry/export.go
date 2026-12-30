// Export formats. The internal model is typed records. OWL 2, SHACL, JSON Schema, LinkML and JSON are views of it.
// Formats that need the knowledge or alignment domains go through the Extras port.

package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ALIGN is the alignment vocabulary's namespace, whose annotation properties every OWL export declares.
const ALIGN = "https://argus.example/align#"

// DATATYPE is the namespace of the datatypes of our own in an OWL export: money, and an enum without values.
const DATATYPE = "https://argus.example/datatype#"

// reviewHelp says what each review state means.
var reviewHelp = [][2]string{{"UNREVIEWED", "made by an agent, nobody has looked at it"},
	{"REVIEWED", "created or changed by a person"}, {"ACCEPTED", "confirmed unchanged by a person"},
	{"REJECTED", "rejected by a person, kept for audit"}}

// xsdOf maps a data property's range to its XSD datatype.
var xsdOf = map[string]string{"string": "string", "enum": "string", "number": "decimal", "integer": "integer",
	"date": "date", "money": "string", "boolean": "boolean"}

// Format is the file name and media type of an export format.
type Format struct {
	Filename  string
	MediaType string
}

// Formats lists every export format.
var Formats = map[string]Format{"owl": {"ontology.ttl", "text/turtle"}, "shacl": {"shapes.ttl", "text/turtle"},
	"jsonschema": {"extraction.schema.json", "application/json"},
	"linkml":     {"ontology.linkml.yaml", "application/yaml"}, "json": {"ontology.json", "application/json"},
	"sssom":          {"mappings.sssom.tsv", "text/tab-separated-values"},
	"jsonld-context": {"context.jsonld", "application/ld+json"}, "instances": {"instances.ttl", "text/turtle"},
	"instances-jsonld": {"instances.jsonld", "application/ld+json"}}

// ErrFormat says that an export format does not exist, or what it needs.
type ErrFormat struct {
	Format string
	Needs  string
}

// Error says what is wrong with the format.
func (e ErrFormat) Error() string {
	if e.Needs == "" {
		return "unknown format " + e.Format
	}
	return "format " + e.Format + " needs " + e.Needs
}

// IRI is the IRI of a schema element.
func IRI(id string) rdf.Term {
	return rdf.Element(id)
}

// Datatype is the XSD datatype of a data property's range, xsd:string when the range is unknown.
func Datatype(rng string) rdf.Term {
	if d, ok := xsdOf[rng]; ok {
		return xsd(d)
	}
	return xsd("string")
}

// xsd is an XSD datatype IRI.
func xsd(name string) rdf.Term {
	return rdf.I(rdf.XSD + name)
}

// Bind binds the prefixes every export uses.
func Bind(g *rdf.Graph) *rdf.Graph {
	for _, p := range [][2]string{{"ont", rdf.ONT}, {"id", rdf.RES}, {"sh", rdf.SH}, {"skos", rdf.SKOS},
		{"owl", rdf.OWL}, {"bt", rdf.BT}, {"prov", rdf.PROV}, {"rev", rdf.REV}} {
		g.Bind(p[0], p[1])
	}
	return g
}

// vocabulary terms used below.
var (
	rdfType = rdf.I(rdf.RDF + "type")
	label   = rdf.I(rdf.RDFS + "label")
	owlAnn  = rdf.I(rdf.OWL + "AnnotationProperty")
	skosDef = rdf.I(rdf.SKOS + "definition")
)

// validity writes the valid time of an element as annotations (OWL has no native notion of it).
func validity(g *rdf.Graph, u rdf.Term, from, to *string) {
	for _, x := range []struct {
		v    *string
		pred string
	}{{from, "validFrom"}, {to, "validTo"}} {
		if basic.Deref(x.v) != "" {
			g.Add(rdf.I(rdf.BT+x.pred), rdfType, owlAnn)
			g.Add(u, rdf.I(rdf.BT+x.pred), rdf.TimeLiteral(*x.v))
		}
	}
}

// ToOWL is the ontology as OWL 2. point, when set, is the point of the plane the export describes.
func ToOWL(o *Ontology, point *bitemporal.Point) *rdf.Graph {
	g := Bind(rdf.NewGraph())
	ont := rdf.I(rdf.ONT)
	g.Add(ont, rdfType, rdf.I(rdf.OWL+"Ontology"))
	g.Add(ont, rdf.I(rdf.OWL+"versionInfo"), rdf.L(o.VersionString()))
	if point != nil {
		if point.ValidAt != "" {
			g.Add(ont, rdf.I(rdf.BT+"validAt"), rdf.TimeLiteral(point.ValidAt))
		}
		if point.TxAt != "" {
			g.Add(ont, rdf.I(rdf.BT+"txAt"), rdf.TimeLiteral(point.TxAt))
		}
	}
	for _, c := range o.ActiveClasses() {
		owlClass(g, c)
	}
	for _, p := range o.ActiveProperties("") {
		owlProperty(g, p)
	}
	return g
}

// owlClass writes one class.
func owlClass(g *rdf.Graph, c *ClassDef) {
	u := IRI(c.ID)
	g.Add(u, rdfType, rdf.I(rdf.OWL+"Class"))
	g.Add(u, label, rdf.L(c.Label))
	if c.Definition != "" {
		g.Add(u, skosDef, rdf.L(c.Definition))
	}
	for _, a := range c.Aliases {
		g.Add(u, rdf.I(rdf.SKOS+"altLabel"), rdf.L(a))
	}
	if basic.Deref(c.Parent) != "" {
		g.Add(u, rdf.I(rdf.RDFS+"subClassOf"), IRI(*c.Parent))
	}
	for _, d := range c.DisjointWith {
		g.Add(u, rdf.I(rdf.OWL+"disjointWith"), IRI(d))
	}
	if basic.Deref(c.Key) != "" {
		g.Add(u, rdf.I(rdf.OWL+"hasKey"), g.List([]rdf.Term{IRI(*c.Key)}))
	}
	validity(g, u, c.ValidFrom, c.ValidTo)
}

// owlProperty writes one property.
func owlProperty(g *rdf.Graph, p *PropertyDef) {
	u := IRI(p.ID)
	if p.Kind == "object" {
		g.Add(u, rdfType, rdf.I(rdf.OWL+"ObjectProperty"))
		g.Add(u, rdf.I(rdf.RDFS+"range"), IRI(p.Range))
	} else {
		g.Add(u, rdfType, rdf.I(rdf.OWL+"DatatypeProperty"))
		g.Add(u, rdf.I(rdf.RDFS+"range"), owlDatatype(g, p))
	}
	g.Add(u, label, rdf.L(p.Label))
	g.Add(u, rdf.I(rdf.RDFS+"domain"), IRI(p.Domain))
	if p.Definition != "" {
		g.Add(u, skosDef, rdf.L(p.Definition))
	}
	for _, a := range p.Aliases {
		g.Add(u, rdf.I(rdf.SKOS+"altLabel"), rdf.L(strings.TrimLeft(a, "~")))
	}
	if p.Cardinality == "one" {
		g.Add(u, rdfType, rdf.I(rdf.OWL+"FunctionalProperty"))
	}
	if basic.Deref(p.Inverse) != "" {
		g.Add(u, rdf.I(rdf.OWL+"inverseOf"), IRI(*p.Inverse))
	}
	validity(g, u, p.ValidFrom, p.ValidTo)
}

// owlDatatype is the datatype of a data property. One that XSD does not have gets a declaration, so that an import
// finds it again: an enum is the list of its values, money has a name of its own.
func owlDatatype(g *rdf.Graph, p *PropertyDef) rdf.Term {
	d := rdf.I(DATATYPE + p.Range)
	switch {
	case p.Range == "enum" && len(p.EnumValues) > 0:
		d = g.NewBNode()
		g.Add(d, rdf.I(rdf.OWL+"oneOf"), enumList(g, p))
	case p.Range != "enum" && p.Range != "money":
		return Datatype(p.Range)
	}
	g.Add(d, rdfType, rdf.I(rdf.RDFS+"Datatype"))
	return d
}

// enumList writes the values of an enum as a list.
func enumList(g *rdf.Graph, p *PropertyDef) rdf.Term {
	items := make([]rdf.Term, len(p.EnumValues))
	for i, v := range p.EnumValues {
		items[i] = rdf.L(v)
	}
	return g.List(items)
}

// sh is a SHACL term.
func sh(name string) rdf.Term {
	return rdf.I(rdf.SH + name)
}

// ToSHACL is one node shape per class (range, datatype, cardinality, enum) plus a domain shape per property.
func ToSHACL(o *Ontology) *rdf.Graph {
	g := Bind(rdf.NewGraph())
	props := o.ActiveProperties("")
	for _, c := range o.ActiveClasses() {
		shape := IRI(c.ID + "Shape")
		g.Add(shape, rdfType, sh("NodeShape"))
		g.Add(shape, sh("targetClass"), IRI(c.ID))
		g.Add(shape, sh("name"), rdf.L(c.Label))
		if c.Definition != "" {
			g.Add(shape, sh("description"), rdf.L(c.Definition))
		}
		for _, p := range props {
			if p.Domain == c.ID {
				propertyShape(g, shape, p)
			}
		}
		for _, d := range c.DisjointWith {
			n := g.NewBNode()
			g.Add(shape, sh("not"), n)
			g.Add(n, sh("class"), IRI(d))
		}
	}
	for _, p := range props {
		shape := IRI(p.ID + "DomainShape")
		g.Add(shape, rdfType, sh("NodeShape"))
		g.Add(shape, sh("targetSubjectsOf"), IRI(p.ID))
		g.Add(shape, sh("class"), IRI(p.Domain))
	}
	return g
}

// propertyShape writes the property shape of one property on its domain's node shape.
func propertyShape(g *rdf.Graph, shape rdf.Term, p *PropertyDef) {
	ps := g.NewBNode()
	g.Add(shape, sh("property"), ps)
	g.Add(ps, sh("path"), IRI(p.ID))
	g.Add(ps, sh("name"), rdf.L(p.Label))
	if p.Kind == "object" {
		g.Add(ps, sh("class"), IRI(p.Range))
	} else {
		g.Add(ps, sh("datatype"), xsd(xsdOf[p.Range]))
		if p.Range == "enum" && len(p.EnumValues) > 0 {
			g.Add(ps, sh("in"), enumList(g, p))
		}
	}
	if p.Cardinality == "one" {
		g.Add(ps, sh("maxCount"), rdf.Int(1))
	}
}

// ReviewTag is the review state of one target: its tag, who set it and when.
type ReviewTag struct {
	Tag string
	By  string
	At  string
}

// TagOf is the review tag of a class or property given its id, origin and status.
func TagOf(id, origin, status string, tags map[string]ReviewTag) string {
	if t, ok := tags[id]; ok {
		return t.Tag
	}
	if status == "rejected" {
		return "REJECTED"
	}
	if origin == "human" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// schemaReview says on each active class and property what review state it is in, who put it there and when.
// It returns how many subjects it annotated.
func schemaReview(g *rdf.Graph, o *Ontology, tags map[string]ReviewTag) int {
	type target struct{ id, origin, status string }
	var ts []target
	for _, c := range o.ActiveClasses() {
		ts = append(ts, target{c.ID, c.Origin, c.Status})
	}
	for _, p := range o.ActiveProperties("") {
		ts = append(ts, target{p.ID, p.Origin, p.Status})
	}
	if len(ts) == 0 {
		return 0
	}
	ReviewVocabulary(g)
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	for _, t := range ts {
		u := IRI(t.id)
		g.Add(u, rev("status"), rev(TagOf(t.id, t.origin, t.status, tags)))
		if r, ok := tags[t.id]; ok {
			if r.By != "" {
				g.Add(u, rev("reviewedBy"), rdf.L(r.By))
			}
			if r.At != "" {
				g.Add(u, rev("reviewedAt"), rdf.DateTime(r.At))
			}
		}
	}
	return len(ts)
}

// ReviewVocabulary declares the review states and the three annotation properties.
func ReviewVocabulary(g *rdf.Graph) {
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	g.Add(rev("ReviewStatus"), rdfType, rdf.I(rdf.OWL+"Class"))
	g.Add(rev("ReviewStatus"), label, rdf.L("review status"))
	for _, p := range [][2]string{{"status", "review status"}, {"reviewedBy", "reviewed by"},
		{"reviewedAt", "reviewed at"}} {
		g.Add(rev(p[0]), rdfType, owlAnn)
		g.Add(rev(p[0]), label, rdf.L(p[1]))
	}
	for _, h := range reviewHelp {
		g.Add(rev(h[0]), rdfType, rev("ReviewStatus"))
		g.Add(rev(h[0]), rdfType, rdf.I(rdf.OWL+"NamedIndividual"))
		g.Add(rev(h[0]), label, rdf.L(h[0][:1]+strings.ToLower(h[0][1:])))
		g.Add(rev(h[0]), skosDef, rdf.L(h[1]))
	}
}

// noMappings is what add_mappings writes with no mapping rows: the alignment annotation properties.
func noMappings(g *rdf.Graph) {
	g.Bind("align", ALIGN)
	for _, p := range []string{"confidence", "status", "decidedBy", "decidedAt", "evidence"} {
		g.Add(rdf.I(ALIGN+p), rdfType, owlAnn)
	}
}

// jsonObj is a JSON object that keeps its key order.
type jsonObj []jsonKV

// jsonKV is one key and value of a JSON object.
type jsonKV struct {
	K string
	V any
}

// MarshalJSON writes the object in key order.
func (o jsonObj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv.K)
		v, err := marshalNoEscape(kv.V)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshalNoEscape marshals without HTML escaping.
func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// indentedJSON writes a value as JSON with two spaces of indent and everything beyond ASCII escaped.
func indentedJSON(v any) (string, error) {
	raw, err := marshalNoEscape(v)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return "", err
	}
	var out strings.Builder
	for _, r := range b.String() {
		if r < 0x80 {
			out.WriteRune(r)
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&out, `\u%04x`, u)
		}
	}
	return out.String(), nil
}

// toJSONSchema is the structured-output contract for closed extraction: only known classes and properties.
func toJSONSchema(o *Ontology) any {
	classes := []string{}
	for _, c := range o.ActiveClasses() {
		classes = append(classes, c.Label)
	}
	props := []string{}
	for _, p := range o.ActiveProperties("") {
		props = append(props, p.Label)
	}
	str := jsonObj{{"type", "string"}}
	entity := jsonObj{{"type", "object"}, {"additionalProperties", false},
		{"required", []string{"name", "type", "quote"}},
		{"properties", jsonObj{{"name", str}, {"type", jsonObj{{"enum", classes}}}, {"quote", str}}}}
	fact := jsonObj{{"type", "object"}, {"additionalProperties", false},
		{"required", []string{"subject", "property", "status", "quote"}},
		{"properties", jsonObj{{"subject", str}, {"property", jsonObj{{"enum", props}}}, {"object", str},
			{"value", str}, {"status", jsonObj{{"enum", []string{"asserted", "negated", "hypothetical", "requested"}}}},
			{"quote", str}}}}
	return jsonObj{{"$schema", "https://json-schema.org/draft/2020-12/schema"},
		{"title", "extraction-" + o.VersionString()}, {"type", "object"}, {"additionalProperties", false},
		{"required", []string{"entities", "facts"}},
		{"properties", jsonObj{{"entities", jsonObj{{"type", "array"}, {"items", entity}}},
			{"facts", jsonObj{{"type", "array"}, {"items", fact}}},
			{"unmapped", jsonObj{{"type", "array"}, {"items", str}}}}}}
}

var slugRe = regexp.MustCompile(`[^\p{L}\p{M}\p{Nd}]+`)

// slug turns a label into a LinkML name.
func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(s, "_"), "_")
}

// linkmlRange maps a data property's range to a LinkML type.
var linkmlRange = map[string]string{"string": "string", "enum": "string", "number": "decimal", "integer": "integer",
	"date": "date", "money": "string", "boolean": "boolean"}

// linkmlSchema is a LinkML schema, with its keys in the usual order.
type linkmlSchema struct {
	ID           string                 `yaml:"id"`
	Name         string                 `yaml:"name"`
	Version      string                 `yaml:"version"`
	DefaultRange string                 `yaml:"default_range"`
	Prefixes     map[string]string      `yaml:"prefixes"`
	Imports      []string               `yaml:"imports"`
	Classes      map[string]linkmlClass `yaml:"classes"`
	Slots        map[string]linkmlSlot  `yaml:"slots"`
}

// linkmlClass is a class of a LinkML schema.
type linkmlClass struct {
	Description string   `yaml:"description,omitempty"`
	IsA         string   `yaml:"is_a,omitempty"`
	Aliases     []string `yaml:"aliases,omitempty"`
	Slots       []string `yaml:"slots,omitempty"`
}

// linkmlSlot is a property of a LinkML schema.
type linkmlSlot struct {
	Description string `yaml:"description,omitempty"`
	Alias       string `yaml:"alias,omitempty"`
	Domain      string `yaml:"domain"`
	Range       string `yaml:"range"`
	Multivalued bool   `yaml:"multivalued"`
}

// linkmlSlots names the slot of each property by its label. A label that several properties have gets the class in
// front, and the id behind when that is not enough, since slots share one list.
func linkmlSlots(o *Ontology, classes map[string]string) map[string]string {
	named := map[string]int{}
	for _, p := range o.ActiveProperties("") {
		named[slug(p.Label)]++
		named[classes[p.Domain]+"_"+slug(p.Label)]++
	}
	out := map[string]string{}
	for _, p := range o.ActiveProperties("") {
		short := slug(p.Label)
		long := classes[p.Domain] + "_" + short
		switch {
		case named[short] == 1:
			out[p.ID] = short
		case named[long] == 1:
			out[p.ID] = long
		default:
			out[p.ID] = long + "_" + slug(p.ID)
		}
	}
	return out
}

// toLinkML writes the ontology as a LinkML schema in YAML.
func toLinkML(o *Ontology) (string, error) {
	names := map[string]string{}
	for _, c := range o.ActiveClasses() {
		names[c.ID] = slug(c.Label)
	}
	schema := linkmlSchema{ID: rdf.ONT, Name: "argus", Version: o.VersionString(), DefaultRange: "string",
		Prefixes: map[string]string{"ont": rdf.ONT, "linkml": "https://w3id.org/linkml/"},
		Imports:  []string{"linkml:types"}, Classes: map[string]linkmlClass{}, Slots: map[string]linkmlSlot{}}
	slotsOf, slots := map[string][]string{}, linkmlSlots(o, names)
	for _, p := range o.ActiveProperties("") {
		slot := linkmlSlot{Description: p.Definition, Domain: names[p.Domain], Range: linkmlRange[p.Range],
			Multivalued: p.Cardinality == "many"}
		if p.Kind == "object" {
			slot.Range = names[p.Range]
		}
		if slots[p.ID] != slug(p.Label) {
			slot.Alias = slug(p.Label)
		}
		schema.Slots[slots[p.ID]] = slot
		slotsOf[p.Domain] = append(slotsOf[p.Domain], slots[p.ID])
	}
	for _, c := range o.ActiveClasses() {
		schema.Classes[names[c.ID]] = linkmlClass{Description: c.Definition, IsA: names[basic.Deref(c.Parent)],
			Aliases: c.Aliases, Slots: slotsOf[c.ID]}
	}
	var out strings.Builder
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(schema); err != nil {
		return "", err
	}
	return out.String(), enc.Close()
}

// Extras is what the formats that need other domains' data plug into: the review tags of the review domain, the
// mappings of the alignment domain and the instance formats of the knowledge domain. Every method may be absent.
type Extras interface {
	// ReviewTags returns the review rows of classes and properties by id.
	ReviewTags(ctx context.Context) (map[string]ReviewTag, error)
	// AddMappings writes the mappings to standard vocabularies into an OWL graph (mappings: accepted, all, none).
	AddMappings(ctx context.Context, g *rdf.Graph, o *Ontology, mappings string) error
	// ExportData serialises a format that needs the knowledge or alignment data (sssom, jsonld-context,
	// instances, instances-jsonld).
	ExportData(ctx context.Context, o *Ontology, format, mappings string, review bool) (string, error)
}

// ExportOptions are the choices of one export.
type ExportOptions struct {
	Mappings string
	Review   bool
	Point    *bitemporal.Point
	Store    bool
	Extras   Extras
}

// Export serialises the ontology in a format as text. Formats tells its media type. With Store set (the export is
// made from the database, as every API export is) the OWL export also carries the review status of every class
// and property and the alignment annotations.
func Export(ctx context.Context, o *Ontology, format string, opt ExportOptions) (_ string, err error) {
	ctx, done := telemetry.Work(ctx, "registry", "export")
	defer func() { done(err) }()
	switch format {
	case "owl":
		return exportOWL(ctx, o, opt)
	case "sssom", "jsonld-context", "instances", "instances-jsonld":
		if !opt.Store || opt.Extras == nil {
			return "", ErrFormat{Format: format, Needs: "the database, not only an ontology version"}
		}
		return opt.Extras.ExportData(ctx, o, format, opt.Mappings, opt.Review)
	case "shacl":
		return ToSHACL(o).Turtle(), nil
	case "jsonschema":
		return indentedJSON(toJSONSchema(o))
	case "linkml":
		return toLinkML(o)
	case "json":
		return indentedJSON(o.ToDict())
	}
	return "", ErrFormat{Format: format}
}

// exportOWL writes the OWL export, with review status and mappings when made from the database.
func exportOWL(ctx context.Context, o *Ontology, opt ExportOptions) (string, error) {
	g := ToOWL(o, opt.Point)
	if opt.Store {
		tags := map[string]ReviewTag{}
		if opt.Extras != nil {
			t, err := opt.Extras.ReviewTags(ctx)
			if err != nil {
				return "", err
			}
			tags = t
		}
		if opt.Review {
			schemaReview(g, o, tags)
		}
		if opt.Extras != nil && opt.Mappings != "none" {
			if err := opt.Extras.AddMappings(ctx, g, o, opt.Mappings); err != nil {
				return "", err
			}
		} else {
			noMappings(g)
		}
	}
	return g.Turtle(), nil
}
