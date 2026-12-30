// Importing: an OWL document into the registry and the statements. What the registry can hold goes there: classes with
// one parent, relations with one domain and one range. Everything else becomes statements about those ids.

package reasoner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/owl"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

const (
	maxDocument = 16 << 20
	maxAxioms   = 20_000
	maxListed   = 500
)

// Import reads an OWL document and writes what it says.
func (s *Service) Import(ctx context.Context, r *connect.Request[reasonerv1.ImportRequest]) (
	*connect.Response[reasonerv1.ImportResponse], error) {
	doc, err := readOWL(r.Msg)
	if err != nil {
		return nil, invalid(err)
	}
	sc, err := rpc.ScopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	var out *reasonerv1.ImportResponse
	err = s.Store.Change(ctx, sc, func(ctx context.Context) error {
		out, err = s.imported(ctx, sc, r.Msg, doc)
		return err
	})
	return rpc.Reply(out, err)
}

// readOWL reads the document of a request.
func readOWL(m *reasonerv1.ImportRequest) (*owl.Document, error) {
	text := m.GetDocument()
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("the document is empty")
	}
	if len(text) > maxDocument {
		return nil, fmt.Errorf("the document is larger than %d MB", maxDocument>>20)
	}
	read := rdf.ReadTurtle
	xml := strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(text, "\ufeff")), "<?xml") ||
		strings.Contains(text[:min(len(text), 4096)], "<rdf:RDF")
	if m.GetFormat() == reasonerv1.ImportFormat_IMPORT_FORMAT_RDF_XML ||
		m.GetFormat() == reasonerv1.ImportFormat_IMPORT_FORMAT_UNSPECIFIED && xml {
		read = rdf.ReadRDFXML
	}
	g, err := read(text, "")
	if err != nil {
		return nil, fmt.Errorf("the document cannot be read: %w", err)
	}
	doc := owl.Read(g)
	if n := len(doc.Terms) + len(doc.Statements); n > maxAxioms {
		return nil, fmt.Errorf("the document has %d terms and axioms, and at most %d can be imported at once",
			n, maxAxioms)
	}
	if len(doc.Terms)+len(doc.Statements)+len(doc.Skipped) == 0 {
		return nil, errors.New("the document says nothing in OWL")
	}
	return doc, nil
}

// imported plans the import, judges it and writes it when it may be.
func (s *Service) imported(ctx context.Context, sc scope.Scope, m *reasonerv1.ImportRequest, doc *owl.Document) (
	_ *reasonerv1.ImportResponse, err error) {
	ctx, done := telemetry.Work(ctx, "reasoner", "import")
	defer func() { done(err) }()
	v, err := s.open(ctx, sc, nil)
	if err != nil {
		return nil, err
	}
	data, err := v.export(ctx, "instances")
	if err != nil {
		return nil, err
	}
	v.meet(data)
	p := newPlan(v, doc)
	p.make()
	p.sts = p.usable(p.sts)
	add := p.fresh()
	out := p.report(add)
	w := *v
	w.names = p.names
	judged := &reasonerv1.ChangeResponse{}
	after := append(append(append([]*reasonerv1.Statement{}, v.sts...), ontologyStatements(p.added)...), add...)
	if err := w.judge(judged, after); err != nil {
		return nil, err
	}
	out.Contradictions, out.Warnings = judged.GetContradictions(), judged.GetWarnings()
	for _, st := range add[:min(len(add), maxListed)] {
		out.Statements = append(out.Statements, w.worded(st))
	}
	refused := len(out.GetContradictions()) > 0 && m.GetPolicy() != reasonerv1.Policy_POLICY_ACCEPT_ALL
	if out.ChangeSetId, err = s.register(ctx, v, m, p.ops, m.GetDryRun() || refused); err != nil {
		return nil, err
	}
	if m.GetDryRun() || refused {
		return out, nil
	}
	out.Committed = true
	return out, s.Store.Add(ctx, sc, add, importer(ctx, m))
}

// importer is who imports: the author of the request, marked as an import so that nothing is locked by it.
func importer(ctx context.Context, m *reasonerv1.ImportRequest) *commonv1.Author {
	return &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_IMPORT, Id: rpc.By(ctx, m.GetAuthor()).GetId()}
}

// register applies the plan's ops to the registry. They are tried first, so that they are written all or none.
func (s *Service) register(ctx context.Context, v *view, m *reasonerv1.ImportRequest, ops []*registryv1.Op,
	dry bool) (string, error) {
	if len(ops) == 0 {
		return "", nil
	}
	req := &registryv1.ApplyRequest{Scope: v.scope(), Ops: ops, Author: importer(ctx, m), DryRun: true,
		Reason: strings.TrimSpace("OWL import " + m.GetSource())}
	for _, trial := range []bool{true, false} {
		if !trial && dry {
			break
		}
		req.DryRun = trial
		r, err := s.Registry.Apply(ctx, connect.NewRequest(req))
		if err != nil {
			return "", err
		}
		if f := r.Msg.GetFailures(); len(f) > 0 {
			return "", fault.Conflict("the ontology refuses %d of %d changes, first: %s", len(f), len(ops),
				f[0].GetMessage())
		}
		if !trial {
			return r.Msg.GetChangeSet().GetId(), nil
		}
	}
	return "", nil
}

// fresh lists the plan's statements that are not known yet, each once, with ids.
func (p *plan) fresh() []*reasonerv1.Statement {
	known := map[string]bool{}
	for _, st := range append(append([]*reasonerv1.Statement{}, p.v.sts...), ontologyStatements(p.added)...) {
		known[saying(st)] = true
	}
	var out []*reasonerv1.Statement
	for _, st := range p.sts {
		if key := saying(st); !known[key] {
			known[key] = true
			st.Id = textutil.NewID("st")
			out = append(out, st)
		}
	}
	return out
}

// saying is what a statement says and for when, as a key.
func saying(st *reasonerv1.Statement) string {
	x := &reasonerv1.Statement{Axiom: st.GetAxiom()}
	if v := st.GetValidity(); v.GetFrom() != nil || v.GetTo() != nil {
		x.Validity = v
	}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(x)
	if err != nil {
		return st.GetId()
	}
	return string(b)
}

// usable drops the statements the rules cannot use and lists them as skipped. Of two classes that mean the same, the
// half that can be used stays.
func (p *plan) usable(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	bad := map[int]string{}
	for _, u := range engine.Refused(sts) {
		bad[u.Index] = u.Msg
	}
	var out, halves []*reasonerv1.Statement
	for i, st := range sts {
		why, refused := bad[i]
		items := st.GetEquivalentClasses().GetItems()
		switch {
		case !refused:
			out = append(out, st)
		case len(items) == 2:
			halves = append(halves, engine.SubClass(items[0], items[1]), engine.SubClass(items[1], items[0]))
		default:
			p.skipped = append(p.skipped, &reasonerv1.SkippedAxiom{Text: p.names.say(engine.StatementWords(st)),
				Reason: why})
		}
	}
	if len(halves) > 0 {
		out = append(out, p.usable(halves)...)
	}
	return out
}

// report writes what became of the document's terms and axioms.
func (p *plan) report(add []*reasonerv1.Statement) *reasonerv1.ImportResponse {
	out := &reasonerv1.ImportResponse{TermCount: int32(len(p.terms)), StatementCount: int32(len(add)),
		SkippedCount: int32(len(p.skipped)), Annotations: int32(p.doc.Annotations),
		AddedCount: int32(len(p.added.GetClasses()) + len(p.added.GetProperties()))}
	out.Terms = p.terms[:min(len(p.terms), maxListed)]
	out.Skipped = p.skipped[:min(len(p.skipped), maxListed)]
	return out
}
