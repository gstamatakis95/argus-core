// Tests of what the rest of the program asks: who makes a request, what they may do, and who is on a team, and of the
// people the program makes up itself.

package service

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	accessv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// people are made up: a curator of one namespace, and somebody who may read all of them.
var people = []Invented{{Name: "Ann", Role: "curator"}, {Name: "Vera", Role: "viewer"}}

// local makes everybody without a token whoever runs the program, as on a laptop, and gives them a namespace.
func (h *harness) local() context.Context {
	h.svc.Namespaces = listed{"default": {{Name: "lab"}}}
	h.svc.Operator = func(r http.Header) bool { return r.Get("Authorization") == "" }
	return h.t.Context()
}

// lets tells whether the holder of some headers may take an action on a namespace.
func (h *harness) lets(head http.Header, ns, action string) bool {
	h.t.Helper()
	ok, why, err := h.svc.May(h.t.Context(), must(h.svc.Find(h.t.Context(), head)), ns, action)
	if err != nil || ok == (why != "") {
		h.t.Fatalf("%s on %q: %v %q %v", action, ns, ok, why, err)
	}
	return ok
}

// names are those of a team, each with the role.
func names(team []Teammate) []string {
	var out []string
	for _, m := range team {
		out = append(out, m.Name+" "+m.Role)
	}
	return out
}

// TestFindTheOperator acts as whoever runs the program: for themselves, for a member, and for somebody nobody knows.
func TestFindTheOperator(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "", people); err != nil {
			t.Fatal(err)
		}
		for actor, want := range map[string]struct {
			name        string
			all, member bool
		}{"": {"", true, false}, "Somebody%20New": {"Somebody New", true, false}, "ann": {"Ann", false, true}} {
			f := must(h.svc.Find(ctx, http.Header{ActorHeader: {actor}}))
			if f.Name != want.name || f.All != want.all || f.Member != want.member || f.Signed ||
				f.Tenant != "default" {
				t.Errorf("%q is found as %+v", actor, f)
			}
		}
		if !h.lets(http.Header{}, "any", access.MembersManage) || !h.lets(http.Header{ActorHeader: {"Ann"}}, "any",
			access.ReviewDecide) || h.lets(http.Header{ActorHeader: {"Ann"}}, "any", access.MembersManage) {
			t.Error("acting for a member does not give the member's rights")
		}
		if h.lets(http.Header{ActorHeader: {"Ann"}, TenantHeader: {"other"}}, "", access.WorkspaceRead) != true {
			t.Error("a member of one workspace has no name in another")
		}
	})
}

// TestFindByToken signs in with an access token. What the request says about the person changes nothing.
func TestFindByToken(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		made := must(h.svc.AddMember(ctx, connect.NewRequest(&accessv1.AddMemberRequest{Tenant: "default",
			Name: "Scout", Kind: "agent", Role: "member", Grants: []*accessv1.NamespaceGrant{{Namespace: "lab",
				Role: "reviewer"}}}))).Msg
		head := http.Header{"Authorization": {"Bearer " + made.GetToken()}, ActorHeader: {"Ada"}}
		f := must(h.svc.Find(ctx, head))
		if f.Name != "Scout" || !f.Signed || f.All || !f.Member || f.Kind != "agent" {
			t.Fatalf("found %+v", f)
		}
		if !h.lets(head, "lab", access.ReviewDecide) || h.lets(head, "other", access.OntologyRead) ||
			!h.lets(head, "other", access.WorkspaceRead) || !h.lets(head, "other", access.Anyone) {
			t.Error("a role on one namespace is one everywhere, or nowhere")
		}
		if got := must(h.svc.Rights(ctx, f, "other")); !slices.Equal(got, []string{access.WorkspaceRead}) {
			t.Errorf("rights elsewhere: %v", got)
		}
		away := http.Header{"Authorization": head["Authorization"], WebTenantHeader: {"acme"}}
		_, err := h.svc.Find(ctx, away)
		code(t, err, connect.CodePermissionDenied)
		_, err = h.svc.Find(ctx, http.Header{"Authorization": {"Bearer " + made.GetToken() + "0"}})
		code(t, err, connect.CodeUnauthenticated)
		h.svc.Operator = nil
		_, err = h.svc.Find(ctx, http.Header{})
		code(t, err, connect.CodeUnauthenticated)
	})
}

// TestTheTeamOfANamespace lists who can read each namespace, and follows clones and removals.
func TestTheTeamOfANamespace(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "lab", people); err != nil {
			t.Fatal(err)
		}
		team := func(ns string) string { return strings.Join(names(must(h.svc.Team(ctx, "default", ns))), ", ") }
		if got := team("lab") + "|" + team("default"); got != "Ann Curator, Vera Viewer|" {
			t.Errorf("the teams are %s", got)
		}
		if n := must(h.svc.CopyNamespace(ctx, "default", "lab", "copy")); n != 2 || team("copy") != team("lab") {
			t.Errorf("%d roles copied, the copy has %s", n, team("copy"))
		}
		if err := h.svc.Invent(ctx, "default", "board", []Invented{{Name: "Vera", Role: "admin"}}); err != nil {
			t.Fatal(err)
		}
		if n := must(h.svc.CopyNamespace(ctx, "default", "lab", "board")); n != 1 || !strings.Contains(team("board"),
			"Vera Admin") {
			t.Errorf("%d roles copied over the ones there, which are now %s", n, team("board"))
		}
		if err := h.svc.LeaveNamespace(ctx, "default", "lab"); err != nil || team("lab") != "" || team("copy") == "" {
			t.Errorf("after leaving: %s|%s %v", team("lab"), team("copy"), err)
		}
	})
}

// TestIntroduce names whoever runs the program, once, and never with a name somebody has.
func TestIntroduce(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "", people); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"", "  ", "ANN", strings.Repeat("x", 81), "Ada", "Eve"} {
			if err := h.svc.Introduce(ctx, name); err != nil {
				t.Fatal(err)
			}
		}
		if got := names(must(h.svc.Team(ctx, "default", "any"))); !slices.Equal(got, []string{"Ada Owner",
			"Ann Curator", "Vera Viewer"}) {
			t.Errorf("the team is %v", got)
		}
		f := must(h.svc.Find(ctx, http.Header{ActorHeader: {"Ada"}}))
		if !f.All {
			t.Errorf("whoever runs the program loses rights under their own name: %+v", f)
		}
	})
}

// TestInventedPeopleAreOnNoList has people of a sample and one of a demo team, and lists who belongs to the workspace.
func TestInventedPeopleAreOnNoList(t *testing.T) {
	onEach(t, func(t *testing.T, h *harness) {
		ctx := h.local()
		if err := h.svc.Invent(ctx, "default", "", people); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.Enlist(ctx, "default", []Invented{{Name: "Maria", Role: "curator"}}); err != nil {
			t.Fatal(err)
		}
		got := must(h.client.ListMembers(ctx, connect.NewRequest(&accessv1.ListMembersRequest{Tenant: "default"})))
		ms := got.Msg.GetMembers()
		if len(ms) != 2 || ms[0].GetUser().GetName() != "Maria" || ms[1].GetUser().GetName() != "Owner" {
			t.Errorf("the members are %v", ms)
		}
		ws := must(h.client.Me(ctx, connect.NewRequest(&accessv1.MeRequest{})))
		if all := ws.Msg.GetWorkspaces(); len(all) != 1 || all[0].GetMemberCount() != 2 {
			t.Errorf("the workspaces are %v", all)
		}
		for _, m := range must(h.svc.Team(ctx, "default", "any")) {
			if m.Sample != slices.Contains([]string{"Ann", "Vera"}, m.Name) {
				t.Errorf("%s is marked %v", m.Name, m.Sample)
			}
		}
	})
}
