// The RegistryService over a real server and client: apply, read, hierarchy, undo, change sets, diff, validate
// and export, and the scope wall between two tenants.

package registry

import (
	"context"
	"net"
	"strings"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// serve starts the service and returns a client.
func serve(t *testing.T) (registryv1connect.RegistryServiceClient, context.Context) {
	t.Helper()
	s, _ := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer(nil)
	srv.Mount(NewService(s.St).Mount())
	go func() { _ = srv.ServeListener(ctx, ln) }()
	return registryv1connect.NewRegistryServiceClient(rpc.HTTPClient(), "http://"+ln.Addr().String(),
		rpc.ClientOptions()...), scope.With(ctx, scope.Scope{Tenant: "acme", Namespace: "kb1"})
}

// msg returns a response's message and panics on an error, which fails the test.
func msg[T any](r *connect.Response[T], err error) *T {
	if err != nil {
		panic(err)
	}
	return r.Msg
}

var human = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "dana"}

// seedOps are the messages of a small ontology.
func seedOps() []*registryv1.Op {
	return []*registryv1.Op{
		{Op: &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: "c_org", Label: "organization"}}},
		{Op: &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: "c_acc", Label: "account", Parent: "c_org",
			Aliases: []string{"client"}}}},
		{Op: &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: "c_plan", Label: "plan"}}},
		{Op: &registryv1.Op_AddProperty{AddProperty: &registryv1.AddProperty{Id: "p_sub", Label: "subscribes to",
			Kind: registryv1.PropertyKind_PROPERTY_KIND_OBJECT, Domain: "c_acc", Range: "c_plan",
			Cardinality: registryv1.Cardinality_CARDINALITY_ONE}}},
	}
}

// mergePlan merges plan into organization.
var mergePlan = &registryv1.Op{Op: &registryv1.Op_Merge{Merge: &registryv1.Merge{Source: "c_plan", Target: "c_org"}}}

// TestServiceEndToEnd drives every method once.
func TestServiceEndToEnd(t *testing.T) {
	c, ctx := serve(t)
	a := msg(c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{Ops: seedOps(),
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_SEED, Id: "seed"}})))
	require(t, versionOf(a.GetVersion()) == "0.1.0" && len(a.GetChangeSet().GetOps()) == 4, "seed", a)
	dry := msg(c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{DryRun: true, Author: human,
		Ops: []*registryv1.Op{mergePlan, {Op: &registryv1.Op_Rename{Rename: &registryv1.Rename{Target: "nope"}}}}})))
	require(t, versionOf(dry.GetVersion()) == "1.0.0" && len(dry.GetFailures()) == 1 && dry.GetChangeSet() == nil,
		"dry run", dry)
	m := msg(c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{Author: human, Reason: "plans are orgs",
		Ops: []*registryv1.Op{mergePlan}})))
	require(t, versionOf(m.GetVersion()) == "1.0.0" && m.GetChangeSet().GetReason() == "plans are orgs", "merge", m)
	reads(t, c, ctx)
	u := msg(c.Undo(ctx, connect.NewRequest(&registryv1.UndoRequest{ChangeSetId: m.GetChangeSet().GetId(),
		Author: human})))
	check(t, versionOf(u.GetVersion()) == "1.0.1" && u.GetChangeSet().GetKind() == "revert", "undo", u)
	o := msg(c.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{})))
	check(t, len(o.GetOntology().GetClasses()) == 3, "ontology after undo", o)
	old := msg(c.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{Version: versionMsg("1.0.0")})))
	check(t, len(old.GetOntology().GetClasses()) == 2, "ontology 1.0.0", old)
	cs := msg(c.ListChangeSets(ctx, connect.NewRequest(&registryv1.ListChangeSetsRequest{ElementId: "c_plan"})))
	undone := 0
	for _, x := range cs.GetChangeSets() {
		undone += map[bool]int{true: 1}[x.GetUndone()]
	}
	check(t, len(cs.GetChangeSets()) == 3 && undone == 1, "change sets", cs)
	v := msg(c.Validate(ctx, connect.NewRequest(&registryv1.ValidateRequest{Shacl: true})))
	check(t, v.GetConforms(), "validate", v)
	ex := msg(c.Export(ctx, connect.NewRequest(&registryv1.ExportRequest{Format: "owl"})))
	body := string(ex.GetBody())
	check(t, ex.GetFilename() == "ontology.ttl" && strings.Contains(body, "rev:status rev:UNREVIEWED") &&
		strings.Contains(body, "align:confidence a owl:AnnotationProperty"), "export", body)
	refusals(t, c, ctx)
}

// reads checks the read methods after the merge.
func reads(t *testing.T, c registryv1connect.RegistryServiceClient, ctx context.Context) {
	t.Helper()
	el := msg(c.GetElement(ctx, connect.NewRequest(&registryv1.GetElementRequest{Id: "c_plan"})))
	check(t, el.GetResolvedId() == "c_org" && el.GetClassDef().GetLocked(), "get element", el)
	f := msg(c.FindElement(ctx, connect.NewRequest(&registryv1.FindElementRequest{Label: "Clients"})))
	check(t, f.GetClassDef().GetId() == "c_acc", "find", f)
	h := msg(c.Hierarchy(ctx, connect.NewRequest(&registryv1.HierarchyRequest{Id: "c_org"})))
	check(t, len(h.GetChildren()) == 1 && h.GetDepth() == 0, "hierarchy", h)
	isa := msg(c.IsA(ctx, connect.NewRequest(&registryv1.IsARequest{Id: "c_acc", Ancestor: "c_org",
		CommonOf: []string{"c_acc", "c_org"}})))
	check(t, isa.GetHolds() && isa.GetLowestCommonAncestor() == "c_org", "is a", isa)
	d := msg(c.Diff(ctx, connect.NewRequest(&registryv1.DiffRequest{From: versionMsg("0.1.0")})))
	check(t, len(d.GetRemoved()) == 1 && d.GetRemoved()[0].GetId() == "c_plan", "diff", d)
}

// refusals checks the errors: formats without their domain, another tenant, unknown ids, a missing author.
func refusals(t *testing.T, c registryv1connect.RegistryServiceClient, ctx context.Context) {
	t.Helper()
	_, err := c.Export(ctx, connect.NewRequest(&registryv1.ExportRequest{Format: "instances"}))
	check(t, connect.CodeOf(err) == connect.CodeInvalidArgument, "instances without the knowledge domain", err)
	other := msg(c.GetOntology(scope.With(ctx, scope.Scope{Tenant: "other", Namespace: "kb1"}),
		connect.NewRequest(&registryv1.GetOntologyRequest{})))
	check(t, len(other.GetOntology().GetClasses()) == 0, "another tenant sees", other)
	_, err = c.GetElement(ctx, connect.NewRequest(&registryv1.GetElementRequest{Id: "nope"}))
	check(t, connect.CodeOf(err) == connect.CodeNotFound, "unknown element", err)
	_, err = c.Diff(ctx, connect.NewRequest(&registryv1.DiffRequest{}))
	check(t, connect.CodeOf(err) == connect.CodeInvalidArgument, "diff from nothing", err)
	_, err = c.Apply(ctx, connect.NewRequest(&registryv1.ApplyRequest{Ops: seedOps()}))
	check(t, connect.CodeOf(err) == connect.CodeInvalidArgument, "no author", err)
}

// TestOpsRoundTripThroughProto converts every op of the first version's trace to a message and back.
func TestOpsRoundTripThroughProto(t *testing.T) {
	var steps []traceStep
	golden(t, "ops_trace.json.gz", &steps)
	for _, s := range steps {
		k := Kind(s.Op)
		if k == "frobnicate" {
			continue
		}
		back, err := opFromProto(opToProto(s.Op))
		if err != nil {
			t.Fatal(err)
		}
		if Kind(back) != k {
			t.Errorf("%v came back as %v", s.Op, back)
		}
	}
}
