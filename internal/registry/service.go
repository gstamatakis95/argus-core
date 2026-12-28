// The RegistryService handler: every call is bound to the caller's scope and answered from the registry store.

package registry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Edits makes changes to the ontology and takes them back, with the entities and facts that hang on it. Every call
// works in the scope the context carries.
type Edits interface {
	Change(ctx context.Context, ops []Op, authorKind, author, rationale string) (*Result, error)
	Revert(ctx context.Context, csID, reviewer string, force bool) (*Result, error)
}

// Service implements RegistryService. ABox, Extras and Edits are the ports of the knowledge, review and alignment
// domains. Each may be nil. Without the first two the checks and formats that need them are left out, and without
// Edits only the ontology changes.
type Service struct {
	St     *store.Store
	ABox   ABox
	Extras Extras
	Edits  Edits
}

var _ registryv1connect.RegistryServiceHandler = (*Service)(nil)

// NewService makes the handler over a kit store opened with Tables().
func NewService(st *store.Store) *Service {
	return &Service{St: st}
}

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return registryv1connect.NewRegistryServiceHandler(s, opts...)
	}
}

// storeFor binds the registry to the scope of a call: the request's when it names one (a caller bound to a
// tenant may not name another), else the context's.
func (s *Service) storeFor(ctx context.Context, sc *commonv1.Scope) (*Store, error) {
	cur, ok := scope.From(ctx)
	if !ok {
		cur = scope.Default
	}
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		want, err := scope.New(sc.GetTenant(), sc.GetNamespace())
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		if p, ok := rpc.PrincipalOf(ctx); ok && p.Tenant != "" && p.Tenant != want.Tenant {
			return nil, connect.NewError(connect.CodePermissionDenied, errors.New("tenant is not the caller's"))
		}
		cur = want
	}
	st, err := s.St.For(ctx, cur)
	if err != nil {
		return nil, err
	}
	return NewStore(st), nil
}

// edits is what makes the changes in a scope: the port when it is set, else the store alone.
func (s *Service) edits(ctx context.Context, st *Store) (context.Context, Edits) {
	if s.Edits == nil {
		return ctx, st
	}
	return scope.With(ctx, st.St.Scope()), s.Edits
}

// rpcErr maps an error to its RPC code: unknown ids and versions are not found, refused ops fail a precondition.
func rpcErr(err error) error {
	var ke *KeyError
	var oe *OpError
	var used *store.MovedOn
	var ce *connect.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.As(err, &ke):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.As(err, &oe), errors.As(err, &used), errors.Is(err, store.ErrReadOnlyView):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return connect.NewError(connect.CodeInvalidArgument, err)
}

// ontologyAt reads the ontology of a call: at a time point and a version (latest when empty).
func (s *Service) ontologyAt(ctx context.Context, sc *commonv1.Scope, at *commonv1.TimePoint,
	version string) (context.Context, *Ontology, error) {
	st, err := s.storeFor(ctx, sc)
	if err != nil {
		return ctx, nil, err
	}
	ctx = store.WithView(ctx, Point(at))
	o, err := st.Ontology(ctx, version)
	return ctx, o, rpcErr(err)
}

// tags reads the review tags when the review port is set.
func (s *Service) tags(ctx context.Context) (map[string]ReviewTag, error) {
	if s.Extras == nil {
		return map[string]ReviewTag{}, nil
	}
	return s.Extras.ReviewTags(ctx)
}

// GetOntology returns the ontology, every element sorted by label, with its review tag.
func (s *Service) GetOntology(ctx context.Context, req *connect.Request[registryv1.GetOntologyRequest]) (
	*connect.Response[registryv1.GetOntologyResponse], error) {
	m := req.Msg
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), versionOf(m.GetVersion()))
	if err != nil {
		return nil, err
	}
	tags, err := s.tags(ctx)
	if err != nil {
		return nil, rpcErr(err)
	}
	out := &registryv1.Ontology{Version: versionMsg(o.VersionString())}
	d := o.ToDict()
	for _, c := range d.Classes {
		if m.GetIncludeInactive() || c.Status == "accepted" {
			out.Classes = append(out.Classes, classMsg(c, tags))
		}
	}
	for _, p := range d.Properties {
		if m.GetIncludeInactive() || p.Status == "accepted" {
			out.Properties = append(out.Properties, propertyMsg(p, tags))
		}
	}
	return connect.NewResponse(&registryv1.GetOntologyResponse{Ontology: out}), nil
}

// OntologyKeys gives each of some valid times a key. GetOntology answers the same for two times with one key, as long
// as nobody changes the ontology. It is for callers in this process that look at many times.
func (s *Service) OntologyKeys(ctx context.Context, sc *commonv1.Scope, at []*commonv1.TimePoint) ([]string, error) {
	st, err := s.storeFor(ctx, sc)
	if err != nil {
		return nil, err
	}
	days := make([]string, len(at))
	for i, p := range at {
		days[i] = Point(p).ValidAt
	}
	keys, err := st.keysOf(ctx, days)
	return keys, rpcErr(err)
}

// elementResponse writes one element.
func elementResponse(el Element, resolved string, tags map[string]ReviewTag) *registryv1.GetElementResponse {
	out := &registryv1.GetElementResponse{ResolvedId: resolved}
	switch x := el.(type) {
	case *ClassDef:
		out.Element = &registryv1.GetElementResponse_ClassDef{ClassDef: classMsg(x, tags)}
	case *PropertyDef:
		out.Element = &registryv1.GetElementResponse_PropertyDef{PropertyDef: propertyMsg(x, tags)}
	}
	return out
}

// GetElement returns a class or property by id, following merges to the surviving element.
func (s *Service) GetElement(ctx context.Context, req *connect.Request[registryv1.GetElementRequest]) (
	*connect.Response[registryv1.GetElementResponse], error) {
	m := req.Msg
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	id := o.Resolve(m.GetId())
	el := o.Get(id)
	if el == nil {
		return nil, connect.NewError(connect.CodeNotFound, &KeyError{Key: m.GetId()})
	}
	tags, err := s.tags(ctx)
	if err != nil {
		return nil, rpcErr(err)
	}
	return connect.NewResponse(elementResponse(el, id, tags)), nil
}

// FindElement finds an active class or property by label or alias.
func (s *Service) FindElement(ctx context.Context, req *connect.Request[registryv1.FindElementRequest]) (
	*connect.Response[registryv1.GetElementResponse], error) {
	m := req.Msg
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	var el Element
	if m.GetPropertyKind() == registryv1.PropertyKind_PROPERTY_KIND_UNSPECIFIED {
		if c := o.FindClass(m.GetLabel()); c != nil {
			el = c
		}
	}
	if el == nil && !m.GetClassesOnly() {
		kind := ""
		if m.GetPropertyKind() != registryv1.PropertyKind_PROPERTY_KIND_UNSPECIFIED {
			kind = kindName(m.GetPropertyKind())
		}
		if p := o.FindProperty(m.GetLabel(), kind); p != nil {
			el = p
		}
	}
	if el == nil {
		return nil, connect.NewError(connect.CodeNotFound, &KeyError{Key: m.GetLabel()})
	}
	tags, err := s.tags(ctx)
	if err != nil {
		return nil, rpcErr(err)
	}
	return connect.NewResponse(elementResponse(el, *el.common().ID, tags)), nil
}

// Hierarchy returns the ancestors, children, descendants and depth of a class.
func (s *Service) Hierarchy(ctx context.Context, req *connect.Request[registryv1.HierarchyRequest]) (
	*connect.Response[registryv1.HierarchyResponse], error) {
	m := req.Msg
	_, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	id := o.Resolve(m.GetId())
	if _, ok := o.Classes[id]; !ok {
		return nil, connect.NewError(connect.CodeNotFound, &KeyError{Key: m.GetId()})
	}
	return connect.NewResponse(&registryv1.HierarchyResponse{Ancestors: o.Ancestors(id), Children: o.Children(id),
		Descendants: o.Descendants(id), Depth: int32(o.Depth(id))}), nil
}

// IsA tells whether a class is another or below it, and gives the lowest common ancestor of common_of.
func (s *Service) IsA(ctx context.Context, req *connect.Request[registryv1.IsARequest]) (
	*connect.Response[registryv1.IsAResponse], error) {
	m := req.Msg
	_, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), "")
	if err != nil {
		return nil, err
	}
	out := &registryv1.IsAResponse{Holds: o.IsA(m.GetId(), m.GetAncestor())}
	if len(m.GetCommonOf()) > 0 {
		out.LowestCommonAncestor = o.LCA(m.GetCommonOf())
	}
	return connect.NewResponse(out), nil
}

// authorKind maps an author to the op author kind. An importer writes as the seed does.
func authorKind(a *commonv1.Author) (string, error) {
	switch a.GetKind() {
	case commonv1.AuthorKind_AUTHOR_KIND_AGENT:
		return "agent", nil
	case commonv1.AuthorKind_AUTHOR_KIND_HUMAN:
		return "human", nil
	case commonv1.AuthorKind_AUTHOR_KIND_SEED, commonv1.AuthorKind_AUTHOR_KIND_IMPORT:
		return "seed", nil
	}
	return "", connect.NewError(connect.CodeInvalidArgument, errors.New("author.kind is required"))
}

// authorID is who wrote: the author's id, else the kind.
func authorID(a *commonv1.Author, kind string) string {
	if a.GetId() != "" {
		return a.GetId()
	}
	return kind
}

// failures writes refused ops.
func failures(fs []Failed) []*registryv1.OpFailure {
	out := make([]*registryv1.OpFailure, len(fs))
	for i, f := range fs {
		out[i] = &registryv1.OpFailure{Index: int32(f.Index), Code: f.Code, Message: f.Err}
	}
	return out
}

// Apply applies ops as one change set (or, with dry_run, only reports what would happen).
func (s *Service) Apply(ctx context.Context, req *connect.Request[registryv1.ApplyRequest]) (
	*connect.Response[registryv1.ApplyResponse], error) {
	m := req.Msg
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	kind, err := authorKind(m.GetAuthor())
	if err != nil {
		return nil, err
	}
	ops := make([]Op, len(m.GetOps()))
	for i, x := range m.GetOps() {
		if ops[i], err = opFromProto(x); err != nil {
			return nil, rpcErr(err)
		}
	}
	if m.GetDryRun() {
		res, _, err := st.DryRun(ctx, ops, kind)
		if err != nil {
			return nil, rpcErr(err)
		}
		return connect.NewResponse(&registryv1.ApplyResponse{Version: versionMsg(res.Version),
			Failures: failures(res.Failed)}), nil
	}
	in, edits := s.edits(ctx, st)
	res, err := edits.Change(in, ops, kind, authorID(m.GetAuthor(), kind), m.GetReason())
	if err != nil {
		return nil, rpcErr(err)
	}
	return s.applyResponse(ctx, st, res)
}

// applyResponse writes the outcome of a change set.
func (s *Service) applyResponse(ctx context.Context, st *Store, res *Result) (
	*connect.Response[registryv1.ApplyResponse], error) {
	out := &registryv1.ApplyResponse{Version: versionMsg(res.Version), Failures: failures(res.Failed)}
	if res.ChangesetID != "" {
		row, err := st.St.Get(ctx, ChangeSets, res.ChangesetID)
		if err != nil {
			return nil, rpcErr(err)
		}
		if out.ChangeSet, err = s.changeSetMsg(ctx, st, row); err != nil {
			return nil, rpcErr(err)
		}
	}
	return connect.NewResponse(out), nil
}

// changeSetMsg writes a change set row with its ops.
func (s *Service) changeSetMsg(ctx context.Context, st *Store, r store.Row) (*registryv1.ChangeSet, error) {
	ops, err := st.OpsOf(ctx, store.Str(r, "id"))
	if err != nil {
		return nil, err
	}
	kind := commonv1.AuthorKind_AUTHOR_KIND_UNSPECIFIED
	switch store.Str(r, "kind") {
	case "human":
		kind = commonv1.AuthorKind_AUTHOR_KIND_HUMAN
	case "agent", "discovery":
		kind = commonv1.AuthorKind_AUTHOR_KIND_AGENT
	case "seed":
		kind = commonv1.AuthorKind_AUTHOR_KIND_SEED
	}
	out := &registryv1.ChangeSet{Id: store.Str(r, "id"), Version: versionMsg(store.Str(r, "version_after")),
		Author: &commonv1.Author{Kind: kind, Id: store.Str(r, "author")}, Reason: store.Str(r, "rationale"),
		CreatedAt: store.Str(r, "created_at"), Undone: store.Str(r, "status") == "reverted",
		Status: store.Str(r, "status"), Kind: store.Str(r, "kind"),
		BaseVersion: versionMsg(store.Str(r, "base_version"))}
	for _, op := range ops {
		out.Ops = append(out.Ops, opToProto(op))
	}
	return out, nil
}

// Undo reverts a change set. Later ops that touch the same elements block it unless force is set. They come
// back as failures with code "conflict" and the op's sequence number as index.
func (s *Service) Undo(ctx context.Context, req *connect.Request[registryv1.UndoRequest]) (
	*connect.Response[registryv1.ApplyResponse], error) {
	m := req.Msg
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	in, edits := s.edits(ctx, st)
	res, err := edits.Revert(in, m.GetChangeSetId(), authorID(m.GetAuthor(), "reviewer"), m.GetForce())
	if err != nil {
		return nil, rpcErr(err)
	}
	if len(res.Conflicts) > 0 {
		out := &registryv1.ApplyResponse{}
		for _, c := range res.Conflicts {
			b, _ := json.Marshal(c["op"])
			out.Failures = append(out.Failures, &registryv1.OpFailure{Index: int32(store.Int(c, "seq")),
				Code: "conflict", Message: string(b)})
		}
		return connect.NewResponse(out), nil
	}
	return s.applyResponse(ctx, st, res)
}

// ListChangeSets lists change sets newest first, optionally only those whose ops touch an element.
func (s *Service) ListChangeSets(ctx context.Context, req *connect.Request[registryv1.ListChangeSetsRequest]) (
	*connect.Response[registryv1.ListChangeSetsResponse], error) {
	m := req.Msg
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := st.ChangeSetRows(ctx)
	if err != nil {
		return nil, rpcErr(err)
	}
	var sets []*registryv1.ChangeSet
	for _, r := range rows {
		cs, err := s.changeSetMsg(ctx, st, r)
		if err != nil {
			return nil, rpcErr(err)
		}
		if m.GetElementId() == "" || touches(ctx, st, store.Str(r, "id"), m.GetElementId()) {
			sets = append(sets, cs)
		}
	}
	start, _ := strconv.Atoi(m.GetPage().GetCursor())
	size := int(m.GetPage().GetSize())
	if size <= 0 {
		size = 50
	}
	start = min(max(start, 0), len(sets))
	end := min(start+size, len(sets))
	page := &commonv1.PageResponse{Total: int64(len(sets))}
	if end < len(sets) {
		page.Next = strconv.Itoa(end)
	}
	return connect.NewResponse(&registryv1.ListChangeSetsResponse{ChangeSets: sets[start:end], Page: page}), nil
}

// touches tells whether a change set's ops touch an element.
func touches(ctx context.Context, st *Store, csID, element string) bool {
	ops, err := st.OpsOf(ctx, csID)
	if err != nil {
		return false
	}
	for _, op := range ops {
		if slices.Contains(reached(op), element) {
			return true
		}
	}
	return false
}

// Diff compares two versions element by element. from is required, as the REST route requires it, and to defaults to
// the latest.
func (s *Service) Diff(ctx context.Context, req *connect.Request[registryv1.DiffRequest]) (
	*connect.Response[registryv1.DiffResponse], error) {
	m := req.Msg
	if m.GetFrom() == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("from is required"))
	}
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	a, err := st.Ontology(ctx, versionOf(m.GetFrom()))
	if err != nil {
		return nil, rpcErr(err)
	}
	b, err := st.Ontology(ctx, versionOf(m.GetTo()))
	if err != nil {
		return nil, rpcErr(err)
	}
	d := Diff(a, b)
	out := &registryv1.DiffResponse{}
	for _, el := range d.Added {
		after, _ := json.Marshal(el)
		f := el.common()
		kind := "property"
		if el.isClass() {
			kind = "class"
		}
		out.Added = append(out.Added, &registryv1.ElementChange{Id: *f.ID, Kind: kind, Label: *f.Label,
			AfterJson: string(after)})
	}
	out.Removed = changeMsgs(d.Removed)
	out.Changed = changeMsgs(d.Changed)
	return connect.NewResponse(out), nil
}

// changeMsgs writes changed elements: the fields that differ, and their values before and after as JSON objects.
func changeMsgs(cs []Change) []*registryv1.ElementChange {
	var out []*registryv1.ElementChange
	for _, c := range cs {
		before, after := jsonObj{}, jsonObj{}
		ec := &registryv1.ElementChange{Id: c.ID, Kind: c.Kind, Label: c.Label}
		for _, f := range c.Fields {
			ec.Fields = append(ec.Fields, f.Field)
			before = append(before, jsonKV{f.Field, f.From})
			after = append(after, jsonKV{f.Field, f.To})
		}
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		ec.BeforeJson, ec.AfterJson = string(b), string(a)
		out = append(out, ec)
	}
	return out
}

// Validate runs every check. Each violation is an issue of severity violation.
func (s *Service) Validate(ctx context.Context, req *connect.Request[registryv1.ValidateRequest]) (
	*connect.Response[registryv1.ValidateResponse], error) {
	m := req.Msg
	st, err := s.storeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	v, err := st.Validate(ctx, s.ABox, m.GetShacl())
	if err != nil {
		return nil, rpcErr(err)
	}
	out := &registryv1.ValidateResponse{Conforms: v.Total == 0, Counts: map[string]int32{},
		Version: versionMsg(v.Version)}
	for k, n := range v.Counts {
		out.Counts[k] = int32(n)
	}
	for _, x := range v.Violations {
		out.Issues = append(out.Issues, &registryv1.Issue{Check: x.Check,
			Severity: registryv1.Severity_SEVERITY_VIOLATION, Target: x.Target, Message: x.Detail})
	}
	return connect.NewResponse(out), nil
}

// Export serialises the ontology in a format, as of a version and a time point.
func (s *Service) Export(ctx context.Context, req *connect.Request[registryv1.ExportRequest]) (
	*connect.Response[registryv1.ExportResponse], error) {
	m := req.Msg
	ctx, o, err := s.ontologyAt(ctx, m.GetScope(), m.GetAt(), versionOf(m.GetVersion()))
	if err != nil {
		return nil, err
	}
	mappings := m.GetMappings()
	if mappings == "" {
		mappings = "accepted"
	}
	review := m.Review == nil || m.GetReview()
	body, err := Export(ctx, o, m.GetFormat(), ExportOptions{Mappings: mappings, Review: review,
		Point: store.ViewOf(ctx), Store: true, Extras: s.Extras})
	if err != nil {
		return nil, rpcErr(err)
	}
	format := Formats[m.GetFormat()]
	return connect.NewResponse(&registryv1.ExportResponse{Filename: format.Filename, MediaType: format.MediaType,
		Body: []byte(body)}), nil
}
