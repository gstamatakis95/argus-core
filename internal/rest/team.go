// The calls of the people who look after a graph: who you are, discussions and the inbox, the queue of the team, review
// tags and change sets, edits in plain language, what agents suggested or changed, and the samples.

package rest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	namespacesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/namespaces/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	reviewv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// getMe answers GetMe.
func (g *API) getMe(ctx context.Context, _ *reviewv1.GetMeRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return g.meOf(ctx, r)
}

// meOf is who the caller is, their role and what it allows, the team, and the names of those a sample made up.
func (g *API) meOf(ctx context.Context, r *review.Review) (*whoami, error) {
	team, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	who, err := g.Guard.Who(ctx)
	if err != nil {
		return nil, err
	}
	may, err := g.Guard.Access.Rights(ctx, who, scope.Of(ctx).Namespace)
	if err != nil {
		return nil, err
	}
	out := &whoami{Name: rpc.NameOf(ctx), Mode: "open", Tenant: who.Tenant,
		Space: scope.Of(ctx).Namespace, Members: []memberName{}, Samples: []string{}, Rights: basic.OrEmpty(may),
		Can: rights{Curate: slices.Contains(may, access.ReviewDecide),
			Steward: slices.Contains(may, access.OntologyEdit), Admin: slices.Contains(may, access.MembersManage)}}
	if who.Signed {
		out.Mode = "members"
	}
	if who.All {
		out.Role = "Owner"
	}
	for _, m := range team {
		if m.Sample {
			out.Samples = append(out.Samples, m.Name)
		} else {
			out.Members = append(out.Members, memberName{Name: m.Name, Role: m.Role, Kind: m.Kind})
		}
		if textutil.SameName(m.Name, out.Name) {
			out.Name, out.Member, out.Role = m.Name, true, m.Role
		}
	}
	out.Setup = len(out.Members) == 0
	out.Agents, err = r.Agents(ctx)
	return out, err
}

// whoami is the caller as the team sees them. Mode is members when they proved who they are, and open when they only
// say so.
type whoami struct {
	Name    string       `json:"name"`
	Member  bool         `json:"member"`
	Role    string       `json:"role"`
	Mode    string       `json:"mode"`
	Tenant  string       `json:"tenant"`
	Space   string       `json:"namespace"`
	Setup   bool         `json:"setup"`
	Can     rights       `json:"can"`
	Rights  []string     `json:"rights"`
	Members []memberName `json:"members"`
	Samples []string     `json:"samples"`
	// Agents says how to call the agents that did something here, by the name their work is under.
	Agents map[string]string `json:"agents"`
}

// rights sums up what somebody may do, for the screens.
type rights struct {
	Curate  bool `json:"curate"`
	Steward bool `json:"steward"`
	Admin   bool `json:"admin"`
}

// memberName is a member in a list to pick from.
type memberName struct {
	Name string `json:"name"`
	Role string `json:"role"`
	Kind string `json:"kind"`
}

// pulse answers Pulse: the actor is here, who else is, and how much is unread. The route becomes a link
// on the screens of the others, so only an address inside the workbench is taken.
func (g *API) pulse(ctx context.Context, m *reviewv1.PulseRequest) (any, error) {
	if m.GetRoute() != "" && !strings.HasPrefix(m.GetRoute(), "#/") {
		return nil, fault.Invalid("route must be a screen of the workbench, such as #/facts")
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	actor := rpc.NameOf(ctx)
	member, err := r.Member(ctx, actor)
	if err != nil {
		return nil, err
	}
	if member != nil && store.ViewOf(ctx) == nil && !scope.Visiting(ctx) {
		if err := r.Seen(ctx, member.Name, m.GetRoute()); err != nil {
			return nil, err
		}
	}
	here, err := g.here(ctx, r, actor)
	if err != nil {
		return nil, err
	}
	unread, err := r.Store().Count(ctx, review.Notifications, expr.And(expr.Eq("member", actor),
		expr.Eq("read", false)))
	if err != nil {
		return nil, err
	}
	stamp, err := g.stamp(ctx, r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"now": store.Now(), "stamp": stamp, "here": here, "unread": unread}, nil
}

// here lists the other members seen in the last forty seconds.
func (g *API) here(ctx context.Context, r *review.Review, actor string) ([]map[string]any, error) {
	recent := ago(40 * time.Second)
	team, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	seen, err := r.Sightings(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, m := range team {
		if at := seen[m.Name]; at.At > recent && m.Name != actor {
			out = append(out, map[string]any{"name": m.Name, "route": at.Route})
		}
	}
	return out, nil
}

// ago is an instant some time back, as the stores write instants.
func ago(d time.Duration) string {
	return time.Now().UTC().Add(-d).Format("2006-01-02T15:04:05.000") + "+00:00"
}

// stamp changes whenever the log, the feed, the discussions or the tags change.
func (g *API) stamp(ctx context.Context, r *review.Review) (string, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", err
	}
	seq, err := k.Store().Aggregate(ctx, knowledge.Oplog, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil {
		return "", err
	}
	tag, err := r.Store().Aggregate(ctx, review.ReviewTags, nil, store.Agg{Fn: "max", Col: "at"})
	if err != nil {
		return "", err
	}
	ev, err := r.Store().Count(ctx, review.Events, nil)
	if err != nil {
		return "", err
	}
	cm, err := r.Store().Count(ctx, review.Comments, nil)
	if err != nil {
		return "", err
	}
	t := []rune(basic.String(tag[0]))
	return basic.Show(cmp.Or(seq[0], any(0))) + "." + basic.Show(ev) + "." + basic.Show(cm) + "." +
		string(t[max(0, len(t)-12):]), nil
}

// listMembers answers ListMembers.
func (g *API) listMembers(ctx context.Context, m *reviewv1.ListMembersRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	all, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	open, err := r.OpenAssignments(ctx)
	if err != nil {
		return nil, err
	}
	assigned := map[string]int{}
	for _, a := range open {
		assigned[store.Str(a, "assignee")]++
	}
	owned, err := ownedBy(ctx, r, o)
	if err != nil {
		return nil, err
	}
	done, said, err := g.weekCounts(ctx, r)
	if err != nil {
		return nil, err
	}
	seen, err := r.Sightings(ctx)
	if err != nil {
		return nil, err
	}
	fresh := ago(90 * time.Second)
	out := []teammate{}
	for _, m := range all {
		if m.Sample {
			continue
		}
		at := seen[m.Name].At
		out = append(out, teammate{ID: m.ID, Name: m.Name, Kind: m.Kind, Role: m.Role, LastSeen: at,
			Online: at > fresh, Changes: done[m.Name], Comments: said[m.Name], Assigned: assigned[m.Name],
			Owns: basic.OrEmpty(owned[m.Name])})
	}
	return out, nil
}

// teammate is a member in the list of the team, with what they look after and have been doing.
type teammate struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`
	Role     string     `json:"role"`
	LastSeen string     `json:"last_seen"`
	Online   bool       `json:"online"`
	Changes  int        `json:"changes_7d"`
	Comments int        `json:"comments_7d"`
	Assigned int        `json:"assigned"`
	Owns     []labelled `json:"owns"`
}

// ownedBy lists the accepted classes and properties each member owns directly, by label.
func ownedBy(ctx context.Context, r *review.Review, o *registry.Ontology) (map[string][]labelled, error) {
	rows, err := r.Store().Rows(ctx, review.Owners, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string][]labelled{}
	for _, row := range rows {
		id := store.Str(row, "target_id")
		who := store.Str(row, "owner")
		if cl, ok := o.Classes[id]; ok && cl.Status == "accepted" {
			out[who] = append(out[who], labelled{ID: id, Label: cl.Label})
		} else if p, ok := o.Properties[id]; ok && p.Status == "accepted" {
			out[who] = append(out[who], labelled{ID: id, Label: p.Label})
		}
	}
	for _, owned := range out {
		slices.SortStableFunc(owned, func(a, b labelled) int { return cmp.Compare(a.Label, b.Label) })
	}
	return out, nil
}

// labelled is a class or property and what people call it.
type labelled struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// mark is what the team attached to one item: how many comments and open threads it has, who works on it and whose
// it is.
type mark struct {
	Comments int    `json:"n,omitempty"`
	Open     int    `json:"open,omitempty"`
	Assignee string `json:"assignee,omitempty"`
	Owner    string `json:"owner,omitempty"`
}

// getMarks answers GetMarks: open threads, comments, assignee and owner of every item.
func (g *API) getMarks(ctx context.Context, _ *reviewv1.GetMarksRequest) (any, error) {
	return g.marksOf(ctx)
}

// marksOf reads the marks by item. An item without one has no entry.
func (g *API) marksOf(ctx context.Context) (map[string]*mark, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]*mark{}
	at := func(id string) *mark {
		if out[id] == nil {
			out[id] = &mark{}
		}
		return out[id]
	}
	cs, err := r.Store().Rows(ctx, review.Comments, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, cm := range cs {
		m := at(store.Str(cm, "target_id"))
		m.Comments++
		if store.Str(cm, "id") == store.Str(cm, "thread_id") && !store.Bool(cm, "resolved") {
			m.Open++
		}
	}
	open, err := r.OpenAssignments(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range slices.Backward(open) {
		at(store.Str(o, "target_id")).Assignee = store.Str(o, "assignee")
	}
	own, err := r.OwnerMap(ctx, o)
	if err != nil {
		return nil, err
	}
	for id, w := range own {
		at(id).Owner = w
	}
	return out, nil
}

// listComments answers ListComments.
func (g *API) listComments(ctx context.Context, m *reviewv1.ListCommentsRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	ts, err := r.Threads(ctx, m.GetTargetId())
	if err != nil {
		return nil, err
	}
	out := []threadView{}
	for _, t := range ts {
		x := threadView{ID: t.ID, Resolved: t.Resolved, ResolvedBy: basic.Text(t.ResolvedBy), Comments: []commentView{}}
		for _, cm := range t.Comments {
			x.Comments = append(x.Comments, commentView{ID: store.Str(cm, "id"), Body: store.Str(cm, "body"),
				Author: store.Str(cm, "author"), Mentions: basic.OrEmpty(store.Strings(cm, "mentions")),
				CreatedAt: store.Str(cm, "created_at")})
		}
		out = append(out, x)
	}
	return out, nil
}

// threadView is one discussion of an item with its comments, oldest first.
type threadView struct {
	ID         string        `json:"id"`
	Resolved   bool          `json:"resolved"`
	ResolvedBy basic.Text    `json:"resolved_by"`
	Comments   []commentView `json:"comments"`
}

// commentView is one comment.
type commentView struct {
	ID        string   `json:"id"`
	Body      string   `json:"body"`
	Author    string   `json:"author"`
	Mentions  []string `json:"mentions"`
	CreatedAt string   `json:"created_at"`
}

// addComment answers AddComment.
func (g *API) addComment(ctx context.Context, m *reviewv1.AddCommentRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.Comment(ctx, m.GetTargetKind(), m.GetTargetId(), m.GetBody(), m.GetThreadId(), rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": row["id"], "thread_id": row["thread_id"],
		"mentions": basic.OrEmpty(strList(row["mentions"]))}, nil
}

// resolveThread answers ResolveThread.
func (g *API) resolveThread(ctx context.Context, m *reviewv1.ResolveThreadRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	resolved := m.Resolved == nil || m.GetResolved()
	if _, err := r.Resolve(ctx, m.GetId(), resolved, rpc.NameOf(ctx)); err != nil {
		return nil, err
	}
	return map[string]any{"id": m.GetId(), "resolved": resolved}, nil
}

// assign answers Assign.
func (g *API) assign(ctx context.Context, m *reviewv1.AssignRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	var targets []review.TagTarget
	for _, it := range m.GetItems() {
		targets = append(targets, review.TagTarget{Kind: it.GetKind(), ID: it.GetId()})
	}
	n, err := r.Assign(ctx, targets, m.GetAssignee(), m.GetNote(), rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	return map[string]any{"assigned": n, "assignee": m.GetAssignee()}, nil
}

// finishAssignment answers FinishAssignment.
func (g *API) finishAssignment(ctx context.Context, m *reviewv1.FinishAssignmentRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	n, err := r.Finish(ctx, m.GetId())
	return map[string]any{"done": n}, err
}

// setOwner answers SetOwner.
func (g *API) setOwner(ctx context.Context, m *reviewv1.SetOwnerRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.SetOwner(ctx, m.GetTargetId(), m.GetOwner(), rpc.NameOf(ctx)); err != nil {
		return nil, err
	}
	return map[string]any{"target_id": m.GetTargetId(), "owner": m.GetOwner()}, nil
}

// markRead answers MarkRead.
func (g *API) markRead(ctx context.Context, m *reviewv1.MarkReadRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	where := []expr.Expr{expr.Eq("member", rpc.NameOf(ctx)), expr.Eq("read", false)}
	if len(m.GetIds()) > 0 {
		where = append(where, expr.In("id", m.GetIds()...))
	}
	n, err := r.Store().Update(ctx, review.Notifications, expr.And(where...), "", store.Row{"read": true})
	return map[string]any{"read": n}, err
}

// The rest of the calls of the team: the work queue, the conflicts screen, quality, saved views, the
// glossary, discussions in one place, and the full inbox.

// describer names targets for one request, documents included.
type describer struct {
	ctx context.Context
	g   *API
	f   func(kind, id string) (string, string, error)
}

// newDescriber reads the graph once for naming targets.
func (g *API) newDescriber(ctx context.Context, r *review.Review) (*describer, error) {
	f, err := r.Describer(ctx)
	if err != nil {
		return nil, err
	}
	return &describer{ctx: ctx, g: g, f: f}, nil
}

// of is the label and link of a target.
func (d *describer) of(kind, id string) (string, string, error) {
	if kind != "document" {
		return d.f(kind, id)
	}
	docs, err := d.g.d.Docs.Documents(d.ctx, []string{id})
	if doc, ok := docs[id]; ok {
		return doc.Name(), "#/sources/" + id, err
	}
	return id, "#/sources/" + id, err
}

// discussion is one thread as the discussions screen lists it.
type discussion struct {
	ID         string   `json:"id"`
	TargetKind string   `json:"target_kind"`
	TargetID   string   `json:"target_id"`
	Label      string   `json:"label"`
	Link       string   `json:"link"`
	Resolved   bool     `json:"resolved"`
	Author     string   `json:"author"`
	Body       string   `json:"body"`
	CreatedAt  string   `json:"created_at"`
	Replies    int      `json:"replies"`
	LastAt     string   `json:"last_at"`
	LastBy     string   `json:"last_by"`
	People     []string `json:"people"`
	Mentions   []string `json:"mentions"`
}

// discussionPage is a list of discussions, and how many there are in each state.
type discussionPage struct {
	Items  []*discussion  `json:"items"`
	Counts map[string]int `json:"counts"`
}

// discussions lists the threads in a state (open, resolved, all), only the actor's with who=me, latest first.
func (g *API) discussions(ctx context.Context, r *review.Review, state, who, actor string) (*discussionPage, error) {
	rows, err := r.Store().Rows(ctx, review.Comments, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	d, err := g.newDescriber(ctx, r)
	if err != nil {
		return nil, err
	}
	threads := map[string]*discussion{}
	var order []*discussion
	for _, cm := range rows {
		if store.Str(cm, "id") != store.Str(cm, "thread_id") {
			continue
		}
		t := &discussion{ID: store.Str(cm, "id"), TargetKind: store.Str(cm, "target_kind"),
			TargetID: store.Str(cm, "target_id"), Resolved: store.Bool(cm, "resolved"), Author: store.Str(cm, "author"),
			Body: store.Str(cm, "body"), CreatedAt: store.Str(cm, "created_at"), Replies: -1}
		if t.Label, t.Link, err = d.of(t.TargetKind, t.TargetID); err != nil {
			return nil, err
		}
		threads[t.ID] = t
		order = append(order, t)
	}
	for _, cm := range rows {
		if t := threads[store.Str(cm, "thread_id")]; t != nil {
			t.add(cm)
		}
	}
	return discussionsIn(order, state, who, actor), nil
}

// add counts a comment, the first one of the thread included, and who wrote it and is named in it.
func (d *discussion) add(cm store.Row) {
	d.Replies++
	d.LastAt, d.LastBy = store.Str(cm, "created_at"), store.Str(cm, "author")
	d.People = append(d.People, d.LastBy)
	d.Mentions = append(d.Mentions, store.Strings(cm, "mentions")...)
}

// discussionsIn filters the threads and lists the latest first, with how many are open and resolved.
func discussionsIn(threads []*discussion, state, who, actor string) *discussionPage {
	out := &discussionPage{Items: []*discussion{}, Counts: map[string]int{}}
	for _, t := range threads {
		is := "open"
		if t.Resolved {
			is = "resolved"
		}
		out.Counts[is]++
		mine := slices.Contains(t.People, actor) || slices.Contains(t.Mentions, actor)
		if (state == "open" || state == "resolved") && state != is || who == "me" && !mine {
			continue
		}
		t.People, t.Mentions = basic.SortedKeys(basic.SetOf(t.People)), basic.SortedKeys(basic.SetOf(t.Mentions))
		out.Items = append(out.Items, t)
	}
	slices.SortStableFunc(out.Items, func(a, b *discussion) int { return cmp.Compare(b.LastAt, a.LastAt) })
	return out
}

// listDiscussions answers ListDiscussions.
func (g *API) listDiscussions(ctx context.Context, m *reviewv1.ListDiscussionsRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return g.discussions(ctx, r, cmp.Or(m.GetState(), "open"), m.GetWho(), rpc.NameOf(ctx))
}

// getInbox answers GetInbox: notifications, assigned work, owned classes with what is left to check in
// them, the actor's open discussions and the open proposals the actor may decide or wrote.
func (g *API) getInbox(ctx context.Context, _ *reviewv1.GetInboxRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	actor := rpc.NameOf(ctx)
	notes, err := r.Notifications(ctx, actor)
	if err != nil {
		return nil, err
	}
	notes = page(notes, 0, 60)
	unread := 0
	shown := make([]map[string]any, 0, len(notes))
	for _, n := range notes {
		if !store.Bool(n, "read") {
			unread++
		}
		shown = append(shown, withScope(ctx, n))
	}
	work, err := g.assignedTo(ctx, r, actor)
	if err != nil {
		return nil, err
	}
	owned, err := g.ownedWork(ctx, r, actor)
	if err != nil {
		return nil, err
	}
	talks, err := g.discussions(ctx, r, "open", "me", actor)
	if err != nil {
		return nil, err
	}
	props, err := g.inboxProposals(ctx, r, actor)
	if err != nil {
		return nil, err
	}
	return map[string]any{"notifications": shown, "unread": unread, "assigned": work, "owned": owned,
		"discussions": talks.Items, "proposals": props}, nil
}

// assignedTo is the open work assigned to the actor, each with its label and link.
func (g *API) assignedTo(ctx context.Context, r *review.Review, actor string) ([]map[string]any, error) {
	open, err := r.OpenAssignments(ctx)
	if err != nil {
		return nil, err
	}
	d, err := g.newDescriber(ctx, r)
	if err != nil {
		return nil, err
	}
	work := []map[string]any{}
	for _, a := range open {
		if store.Str(a, "assignee") != actor {
			continue
		}
		label, link, err := d.of(store.Str(a, "target_kind"), store.Str(a, "target_id"))
		if err != nil {
			return nil, err
		}
		work = append(work, map[string]any{"id": a["id"], "target_kind": a["target_kind"],
			"target_id": a["target_id"], "label": label, "link": link, "note": a["note"],
			"by": a["assigned_by"], "at": a["created_at"]})
	}
	return work, nil
}

// ownedWork lists the accepted classes the actor owns with their unreviewed entities and facts.
func (g *API) ownedWork(ctx context.Context, r *review.Review, actor string) ([]map[string]any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	own, err := r.OwnerMap(ctx, w.o)
	if err != nil {
		return nil, err
	}
	var mine []string
	for cid, who := range own {
		if cl, ok := w.o.Classes[cid]; ok && who == actor && cl.Status == "accepted" {
			mine = append(mine, cid)
		}
	}
	if len(mine) == 0 {
		return []map[string]any{}, nil
	}
	ents, facts, err := w.unreviewedIn(basic.SetOf(mine))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(mine, func(i, j int) bool { return w.o.Classes[mine[i]].Label < w.o.Classes[mine[j]].Label })
	out := []map[string]any{}
	for _, cid := range mine {
		out = append(out, map[string]any{"id": cid, "label": w.o.Classes[cid].Label, "entities": ents[cid],
			"facts": facts[cid], "review": w.tag(cid, w.o.Classes[cid].Origin)})
	}
	return out, nil
}

// unreviewedIn counts the unreviewed active entities and live facts of each class in a set.
func (w *wb) unreviewedIn(classes map[string]bool) (map[string]int, map[string]int, error) {
	ents, facts := map[string]int{}, map[string]int{}
	for _, e := range w.c.Entities {
		if store.Str(e, "status") == "active" && classes[store.Str(e, "class_id")] && w.tagOf(e) == "UNREVIEWED" {
			ents[store.Str(e, "class_id")]++
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, nil, err
	}
	for _, a := range rows {
		s := w.c.Resolve(store.Str(a, "subject_id"))
		if s != nil && classes[store.Str(s, "class_id")] && w.tagOf(a) == "UNREVIEWED" {
			facts[store.Str(s, "class_id")]++
		}
	}
	return ents, facts, nil
}

// inboxProposals are the open proposals a steward may decide, or the actor wrote.
func (g *API) inboxProposals(ctx context.Context, r *review.Review, actor string) ([]map[string]any, error) {
	me, err := g.meOf(ctx, r)
	if err != nil {
		return nil, err
	}
	steward := me.Can.Steward
	all, err := proposalList(ctx, r, "open")
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, p := range all {
		if steward || p["author"] == actor {
			out = append(out, p)
		}
	}
	return out, nil
}

// listWork answers ListWork.
func (g *API) listWork(ctx context.Context, m *reviewv1.ListWorkRequest) (any, error) {
	offset := int(m.GetOffset())
	limit := cmp.Or(int(m.GetLimit()), 25)
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	res, err := r.WorkQueue(ctx, review.QueueQuery{Actor: rpc.NameOf(ctx), Scope: cmp.Or(m.GetWhose(), "all"),
		Kind: m.GetKind(), Offset: offset, Limit: min(limit, 200), Order: cmp.Or(m.GetOrder(), "active")})
	if err != nil {
		return nil, err
	}
	items := make([]workItem, len(res.Items))
	for i, it := range res.Items {
		items[i] = workItemOf(it)
	}
	out := &workPage{Total: res.Total, Items: items, Order: res.Order, Learned: res.Learned}
	out.Facets.Kind = res.Facets
	return out, nil
}

// workPage is one page of the work queue, how many items there are of each kind, and what the order learned.
type workPage struct {
	Total  int        `json:"total"`
	Items  []workItem `json:"items"`
	Facets struct {
		Kind map[string]int `json:"kind"`
	} `json:"facets"`
	Order   string         `json:"order"`
	Learned map[string]any `json:"learned"`
}

// workItem is one item of the work queue with what it is about. Spot and Learn are set under the learned order.
type workItem struct {
	Kind     string             `json:"kind"`
	ID       string             `json:"id"`
	Score    int                `json:"score"`
	Reasons  []string           `json:"reasons"`
	Assignee basic.Text         `json:"assignee"`
	Owner    basic.Text         `json:"owner"`
	Parts    map[string]float64 `json:"parts"`
	Spot     *bool              `json:"spot,omitempty"`
	Learn    map[string]float64 `json:"learn,omitempty"`
	review.QueueDetail
}

// workItemOf is a queue item as the work queue returns it.
func workItemOf(it *review.QueueItem) workItem {
	out := workItem{Kind: it.Kind, ID: it.ID, Score: it.Score, Reasons: basic.OrEmpty(it.Reasons),
		Assignee: basic.Text(it.Assignee), Owner: basic.Text(it.Owner), Parts: it.Parts, Learn: it.Learn,
		QueueDetail: it.Detail}
	if it.Learn != nil {
		out.Spot = &it.Spot
	}
	return out
}

// getQuality answers GetQuality.
func (g *API) getQuality(ctx context.Context, _ *reviewv1.GetQualityRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return r.Quality(ctx)
}

// listViews answers ListViews.
func (g *API) listViews(ctx context.Context, _ *reviewv1.ListViewsRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Views(ctx, rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		out = append(out, withScope(ctx, v))
	}
	return out, nil
}

// saveView answers SaveView.
func (g *API) saveView(ctx context.Context, m *reviewv1.SaveViewRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	id, err := r.SaveView(ctx, m.GetName(), m.GetView(), m.GetQuery().AsMap(), m.GetShared(), rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, nil
}

// deleteView answers DeleteView.
func (g *API) deleteView(ctx context.Context, m *reviewv1.DeleteViewRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	me, err := g.meOf(ctx, r)
	if err != nil {
		return nil, err
	}
	steward := me.Can.Steward
	if err := r.DeleteView(ctx, m.GetId(), rpc.NameOf(ctx), steward); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": m.GetId()}, nil
}

// getGlossary answers GetGlossary.
func (g *API) getGlossary(ctx context.Context, _ *reviewv1.GetGlossaryRequest) (any, error) {
	return g.glossaryTerms(ctx)
}

// glossaryTerms lists every active class and property as a term, by label.
func (g *API) glossaryTerms(ctx context.Context) ([]*term, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	own, err := w.r.OwnerMap(ctx, w.o)
	if err != nil {
		return nil, err
	}
	inst, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	marks, err := g.marksOf(ctx)
	if err != nil {
		return nil, err
	}
	out := []*term{}
	add := func(t *term, origin string) {
		t.Owner, t.Review = basic.Text(own[t.ID]), w.tag(t.ID, origin)
		if m := marks[t.ID]; m != nil {
			t.Open = m.Open
		}
		out = append(out, t)
	}
	for _, cl := range w.o.ActiveClasses() {
		ctxt := "top-level class"
		if cl.Parent != nil && *cl.Parent != "" {
			ctxt = "a kind of " + w.classLabel(*cl.Parent)
		}
		add(&term{ID: cl.ID, Kind: "class", Label: cl.Label, Definition: cl.Definition,
			Aliases:  basic.OrEmpty(cl.Aliases),
			Examples: basic.OrEmpty(cl.Examples), Locked: cl.Locked, Uses: inst[cl.ID], Context: ctxt}, cl.Origin)
	}
	for _, p := range w.o.ActiveProperties("") {
		card := "many values"
		if p.Cardinality == "one" {
			card = "one value"
		}
		ctxt := w.classLabel(p.Domain) + " to " + w.classLabel(p.Range) + ", " + card
		add(&term{ID: p.ID, Kind: "property", Label: p.Label, Definition: p.Definition,
			Aliases:  basic.OrEmpty(p.Aliases),
			Examples: []string{}, Locked: p.Locked, Uses: facts[p.ID], Context: ctxt}, p.Origin)
	}
	slices.SortStableFunc(out, func(a, b *term) int {
		return cmp.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label))
	})
	return out, nil
}

// term is one glossary entry: a class or a property, what it means and how much it is used.
type term struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Label      string     `json:"label"`
	Definition string     `json:"definition"`
	Aliases    []string   `json:"aliases"`
	Examples   []string   `json:"examples"`
	Owner      basic.Text `json:"owner"`
	Locked     bool       `json:"locked"`
	Review     string     `json:"review"`
	Uses       int        `json:"uses"`
	Open       int        `json:"open"`
	Context    string     `json:"context"`
}

// classLabel is a class's label, else the id itself.
func (w *wb) classLabel(id string) string {
	if c, ok := w.o.Classes[id]; ok {
		return c.Label
	}
	return id
}

// uses counts the active entities of each class and the live facts of each property.
func (w *wb) uses() (map[string]int, map[string]int, error) {
	inst := map[string]int{}
	for _, e := range w.c.Entities {
		if store.Str(e, "status") == "active" {
			inst[store.Str(e, "class_id")]++
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		return nil, nil, err
	}
	facts := map[string]int{}
	for _, a := range rows {
		facts[store.Str(a, "property_id")]++
	}
	return inst, facts, nil
}

// listActivity answers ListActivity: one feed of corrections from the op log and the talk around them.
func (g *API) listActivity(ctx context.Context, m *reviewv1.ListActivityRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 80)
	who, kind := m.GetWho(), m.GetKind()
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	var out []feedItem
	if kind == "" || kind == "edits" {
		if out, err = w.editFeed(); err != nil {
			return nil, err
		}
	}
	if kind != "edits" {
		ev, err := w.eventFeed(kind)
		if err != nil {
			return nil, err
		}
		out = append(out, ev...)
	}
	return foldFeed(out, who, min(limit, 300)), nil
}

// editFeed is one line for each folded run of people's corrections.
func (w *wb) editFeed() ([]feedItem, error) {
	h, err := w.history(histQuery{humansOnly: true, limit: 200})
	if err != nil {
		return nil, err
	}
	var out []feedItem
	for _, gr := range h["items"].([]map[string]any) {
		entries, _ := gr["entries"].([]map[string]any)
		if len(entries) == 0 {
			continue
		}
		first := entries[0]
		link := "#/history?tab=log&people=1"
		if e := basic.String(first["entity"]); e != "" {
			link = "#/entities/" + e
		} else if gr["layer"] == "tbox" && basic.String(gr["version"]) != "" {
			link = "#/history/" + basic.String(gr["version"])
		}
		text := []rune(basic.String(first["text"]))
		t := ""
		if len(text) > 0 {
			t = strings.ToLower(string(text[:1])) + string(text[1:])
		}
		if n, _ := gr["count"].(int); n > 1 {
			t += " and " + basic.Show(n-1) + " more"
		}
		out = append(out, feedItem{Kind: feedEdit, Actor: basic.String(gr["author"]), Text: t, Link: link,
			At: basic.String(gr["at"])})
	}
	return out, nil
}

// eventFeed is the team's events, newest first, at most 200.
func (w *wb) eventFeed(kind string) ([]feedItem, error) {
	var where expr.Expr
	if kind != "" {
		where = expr.Eq("kind", kind)
	}
	rows, err := w.reviewRows(review.Events, where, expr.Desc("created_at"), expr.Desc("id"))
	if err != nil {
		return nil, err
	}
	out := []feedItem{}
	for _, e := range page(rows, 0, 200) {
		out = append(out, feedItem{Kind: store.Str(e, "kind"), Actor: store.Str(e, "actor"),
			Text: store.Str(e, "text"), Link: store.Str(e, "link"), At: store.Str(e, "created_at")})
	}
	return out, nil
}

// feedEdit is the kind of a correction in the feed. Every other kind is one of the team's events.
const feedEdit = "edit"

// feedItem is one line of the activity feed. More counts the corrections by the same person folded into it.
type feedItem struct {
	Kind  string `json:"kind"`
	Actor string `json:"actor"`
	Text  string `json:"text"`
	Link  string `json:"link"`
	At    string `json:"at"`
	More  int    `json:"more,omitempty"`
}

// feedPage is the activity feed and everyone in it.
type feedPage struct {
	Items  []feedItem `json:"items"`
	People []string   `json:"people"`
}

// foldFeed orders the feed newest first and folds a run of one person's corrections into one line.
func foldFeed(all []feedItem, who string, limit int) *feedPage {
	slices.SortStableFunc(all, func(a, b feedItem) int { return cmp.Compare(b.At, a.At) })
	people := map[string]bool{}
	feed := []feedItem{}
	for _, e := range all {
		if who != "" && e.Actor != who {
			continue
		}
		people[e.Actor] = true
		if n := len(feed) - 1; n >= 0 && e.Kind == feedEdit && feed[n].Kind == feedEdit && feed[n].Actor == e.Actor {
			feed[n].More++
			continue
		}
		feed = append(feed, e)
	}
	for i := range feed {
		if e := &feed[i]; e.More > 0 {
			plural := "s"
			if e.More == 1 {
				plural = ""
			}
			e.Text += fmt.Sprintf(", and %d more correction%s before that", e.More, plural)
			e.Link = "#/history?tab=log&people=1"
		}
	}
	return &feedPage{Items: page(feed, 0, limit), People: basic.SortedKeys(people)}
}

// sevenDays is the instant seven days ago, as the store writes times.
func sevenDays() string {
	return time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02T15:04:05.000") + "+00:00"
}

// weekCounts count each person's corrections and comments of the last seven days.
func (g *API) weekCounts(ctx context.Context, r *review.Review) (map[string]int, map[string]int, error) {
	since := sevenDays()
	acts, err := g.actions(ctx, r, since)
	if err != nil {
		return nil, nil, err
	}
	done := map[string]int{}
	for _, a := range acts {
		done[a[0]]++
	}
	cs, err := r.Store().Rows(ctx, review.Comments, store.Query{Where: expr.Gt("created_at", since)})
	if err != nil {
		return nil, nil, err
	}
	said := map[string]int{}
	for _, cm := range cs {
		said[store.Str(cm, "author")]++
	}
	return done, said, nil
}

// actions are (person, day) for every correction since then: the op logs and the status marks that leave no op.
func (g *API) actions(ctx context.Context, r *review.Review, since string) ([][2]string, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.And(expr.Eq("author_kind", "human"), expr.Ge("created_at", since))
	t, err := reg.St.Rows(ctx, registry.OpLog, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	a, err := k.Store().Rows(ctx, knowledge.Oplog, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, row := range append(t, a...) {
		out = append(out, [2]string{store.Str(row, "author"), firstN(store.Str(row, "created_at"), 10)})
	}
	tags, err := r.Store().Rows(ctx, review.ReviewTags, store.Query{Where: expr.Ge("at", since)})
	if err != nil {
		return nil, err
	}
	for _, tg := range tags {
		if tg["target_kind"] != "fact" || tg["tag"] == "REVIEWED" || tg["tag"] == "UNREVIEWED" {
			out = append(out, [2]string{store.Str(tg, "by"), firstN(store.Str(tg, "at"), 10)})
		}
	}
	kept := out[:0]
	for _, x := range out {
		if x[0] != "" {
			kept = append(kept, x)
		}
	}
	return kept, nil
}

// firstN is the first n bytes of s.
func firstN(s string, n int) string {
	return s[:min(n, len(s))]
}

// Schema change proposals, version comparison, the conflicts screen and exports of the team.

// proposalFields are the fields of a proposal a list shows.
var proposalFields = []string{"id", "title", "status", "author", "created_at", "decided_by", "decided_at",
	"version_after", "base_version"}

// proposalList lists the proposals in a state, newest first, with their votes and comments counted.
func proposalList(ctx context.Context, r *review.Review, state string) ([]map[string]any, error) {
	rows, err := r.ProposalsList(ctx, state)
	if err != nil {
		return nil, err
	}
	cs, err := r.Store().Rows(ctx, review.Comments, store.Query{Where: expr.Eq("target_kind", "proposal")})
	if err != nil {
		return nil, err
	}
	talk := map[string]int{}
	for _, cm := range cs {
		talk[store.Str(cm, "target_id")]++
	}
	out := []map[string]any{}
	for _, p := range rows {
		m := map[string]any{}
		for _, k := range proposalFields {
			m[k] = p[k]
		}
		yes, no := 0, 0
		for _, v := range store.Map(p, "votes") {
			switch v {
			case "approve":
				yes++
			case "changes":
				no++
			}
		}
		m["changes"], m["approvals"], m["objections"] = len(store.List(p, "ops")), yes, no
		m["comments"] = talk[store.Str(p, "id")]
		out = append(out, m)
	}
	return out, nil
}

// listProposals answers ListProposals.
func (g *API) listProposals(ctx context.Context, m *reviewv1.ListProposalsRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return proposalList(ctx, r, m.GetStatus())
}

// opsOf reads a list of ops.
func opsOf(v []any) []registry.Op {
	out := []registry.Op{}
	for _, x := range v {
		if m, ok := x.(map[string]any); ok {
			out = append(out, basic.Object(m))
		}
	}
	return out
}

// opsAny lists ops as JSON values.
func opsAny(ops []registry.Op) []any {
	out := make([]any, 0, len(ops))
	for _, op := range ops {
		out = append(out, op)
	}
	return out
}

// impactOf counts what hangs on a class (its entities, with its subclasses', and the facts of its properties)
// or on a property (its facts).
func (w *wb) impactOf() (func(id string) map[string]any, error) {
	inst, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	return func(id string) map[string]any {
		if _, ok := w.o.Classes[id]; !ok {
			return map[string]any{"entities": 0, "facts": facts[id]}
		}
		ne, nf := inst[id], 0
		for _, d := range w.o.Descendants(id) {
			ne += inst[d]
		}
		for _, p := range w.o.PropertyList() {
			if p.Domain == id || p.Range == id {
				nf += facts[p.ID]
			}
		}
		return map[string]any{"entities": ne, "facts": nf}
	}, nil
}

// newNames labels ids of elements the ops would add.
func (w *wb) newNames(ops []registry.Op) labeler {
	names := map[string]string{}
	for _, op := range ops {
		if id := basic.String(op["id"]); id != "" {
			names[id] = basic.String(op["label"])
		}
	}
	return func(x any) string {
		got := w.label(x)
		if s, ok := x.(string); ok && got == s {
			if n, ok := names[s]; ok {
				return n
			}
		}
		return got
	}
}

// preview dry-runs ops on a copy of the ontology: one line each, the diff, what hangs on what they touch and
// which touched elements are locked.
func (w *wb) preview(ops []registry.Op) (map[string]any, error) {
	sim, problems := w.o.Copy(), []any{}
	lab := w.newNames(ops)
	lines := []any{}
	for _, op := range ops {
		_, err := sim.Apply(basic.Object(op), access.Hand(w.ctx))
		if err != nil {
			problems = append(problems, err.Error())
		}
		lines = append(lines, map[string]any{"text": describeOp(op, lab), "op": op, "applies": err == nil})
	}
	of, err := w.impactOf()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	ne, nf := 0, 0
	locked := []any{}
	for _, op := range ops {
		for _, id := range registry.Touched(op) {
			el := w.o.Get(id)
			if el == nil || seen[id] {
				continue
			}
			seen[id] = true
			imp := of(id)
			ne, nf = ne+imp["entities"].(int), nf+imp["facts"].(int)
			if elementLocked(el) {
				locked = append(locked, lab(id))
			}
		}
	}
	return map[string]any{"lines": lines, "diff": registry.Diff(w.o, sim).JSON(), "problems": problems,
		"names": elementNames(sim), "impact": map[string]any{"entities": ne, "facts": nf}, "locked": locked}, nil
}

// elementLocked tells whether a class or property is locked.
func elementLocked(el registry.Element) bool {
	switch v := el.(type) {
	case *registry.ClassDef:
		return v.Locked
	case *registry.PropertyDef:
		return v.Locked
	}
	return false
}

// elementNames labels every class and property of an ontology by id.
func elementNames(o *registry.Ontology) map[string]any {
	out := map[string]any{}
	for _, c := range o.ClassList() {
		out[c.ID] = c.Label
	}
	for _, p := range o.PropertyList() {
		out[p.ID] = p.Label
	}
	return out
}

// previewProposal answers PreviewProposal: plain words and ops become resolved ops with a preview.
func (g *API) previewProposal(ctx context.Context, m *reviewv1.PreviewProposalRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	ops := objects(m.GetOps())
	if strings.TrimSpace(m.GetMessage()) != "" {
		ops = append(ops, curate(m.GetMessage())...)
	}
	valid, problems, err := w.r.ResolveOps(ctx, ops)
	if err != nil {
		return nil, err
	}
	if len(valid) == 0 && len(problems) == 0 {
		problems = []string{"No edit was recognised. Name the classes or properties as they appear in the ontology."}
	}
	out, err := w.preview(valid)
	if err != nil {
		return nil, err
	}
	out["ops"], out["problems"] = opsAny(valid), problems
	return out, nil
}

// propose answers Propose.
func (g *API) propose(ctx context.Context, m *reviewv1.ProposeRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	p, problems, err := r.Propose(ctx, m.GetTitle(), m.GetRationale(), objects(m.GetOps()), rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": p["id"], "problems": problems}, nil
}

// getProposal answers GetProposal: the proposal with its votes and a preview of its changes.
func (g *API) getProposal(ctx context.Context, m *reviewv1.GetProposalRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	p, err := w.r.Proposal(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fault.NotFound("not found: '%s'", m.GetId())
	}
	out := withScope(ctx, store.Copy(p))
	votes := store.Map(p, "votes")
	members := make([]string, 0, len(votes))
	for k := range votes {
		members = append(members, k)
	}
	sort.Strings(members)
	vs := []any{}
	for _, m := range members {
		vs = append(vs, map[string]any{"member": m, "vote": votes[m]})
	}
	out["votes"] = vs
	ops := opsOf(store.List(p, "ops"))
	if store.Str(p, "status") != "open" {
		lab := w.newNames(ops)
		lines := []any{}
		for _, op := range ops {
			lines = append(lines, map[string]any{"text": describeOp(op, lab), "op": op, "applies": true})
		}
		out["preview"] = map[string]any{"lines": lines, "problems": []any{}, "diff": nil, "impact": nil,
			"locked": []any{}}
		return out, nil
	}
	if out["preview"], err = w.preview(ops); err != nil {
		return nil, err
	}
	out["moved_on"] = store.Str(p, "base_version") != w.o.VersionString()
	return out, nil
}

// vote answers Vote.
func (g *API) vote(ctx context.Context, m *reviewv1.VoteRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	p, err := r.Vote(ctx, m.GetId(), m.GetVote(), rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": m.GetId(), "votes": store.Map(p, "votes")}, nil
}

// decideProposal answers DecideProposal: apply, decline or withdraw.
func (g *API) decideProposal(ctx context.Context, m *reviewv1.DecideProposalRequest) (any, error) {
	action := m.GetAction()
	if action != "apply" && action != "decline" && action != "withdraw" {
		return nil, fault.NotFound("apply, decline or withdraw")
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	p, done, err := r.DecideProposal(ctx, m.GetId(), action, m.GetNote(), rpc.NameOf(ctx))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": m.GetId(), "status": p["status"]}
	if done != nil {
		out["version"], out["applied"], out["failed"] = p["version_after"], done.Applied, done.Failed
	}
	return out, nil
}

// compareVersions answers CompareVersions: what changed between two versions, what hangs on it and who changed it.
func (g *API) compareVersions(ctx context.Context, m *registryv1.CompareVersionsRequest) (any, error) {
	frm := m.GetFrom()
	if frm == "" {
		return nil, fault.Invalid("frm is required")
	}
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	a, err := w.reg.Ontology(ctx, frm)
	if err != nil {
		return nil, err
	}
	b, err := w.reg.Ontology(ctx, m.GetTo())
	if err != nil {
		return nil, err
	}
	d := registry.Diff(a, b).JSON()
	of, err := w.impactOf()
	if err != nil {
		return nil, err
	}
	names := elementNames(a)
	maps.Copy(names, elementNames(b))
	touched := map[string]int{"entities": 0, "facts": 0}
	for _, grp := range []string{"added", "changed", "removed"} {
		for _, x := range d[grp].([]any) {
			m := x.(map[string]any)
			m["kind"] = "property"
			if _, ok := b.Classes[basic.String(m["id"])]; ok {
				m["kind"] = "class"
			}
			imp := of(basic.String(m["id"]))
			m["impact"] = imp
			if grp != "added" {
				touched["entities"] += imp["entities"].(int)
				touched["facts"] += imp["facts"].(int)
			}
		}
	}
	people, err := w.versionPeople(frm, b.VersionString())
	if err != nil {
		return nil, err
	}
	d["from"], d["to"], d["names"], d["people"] = frm, b.VersionString(), names, people
	d["summary"] = map[string]any{"added": len(d["added"].([]any)), "changed": len(d["changed"].([]any)),
		"removed": len(d["removed"].([]any)), "classes": []int{len(a.ActiveClasses()), len(b.ActiveClasses())},
		"properties":       []int{len(a.ActiveProperties("")), len(b.ActiveProperties(""))},
		"entities_touched": touched["entities"], "facts_touched": touched["facts"]}
	return d, nil
}

// versionPeople counts the TBox ops after one version up to another by who made them (agents as one).
func (w *wb) versionPeople(frm, to string) (map[string]int, error) {
	rows, err := w.regRows(registry.OpLog, nil, expr.Asc("seq"))
	if err != nil {
		return nil, err
	}
	people := map[string]int{}
	inside, reached := frm == "0.0.0", to == "0.0.0"
	for _, r := range rows {
		v := store.Str(r, "version")
		if reached && v != to {
			break
		}
		reached = v == to
		if inside && v != frm {
			who := "Agents"
			if store.Str(r, "author_kind") == "human" {
				who = store.Str(r, "author")
			}
			people[who]++
		}
		if v == frm {
			inside = true
		}
	}
	return people, nil
}

// listConflicts answers ListConflicts.
func (g *API) listConflicts(ctx context.Context, _ *reviewv1.ListConflictsRequest) (any, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	cg, err := w.r.ConflictList(ctx, 40)
	if err != nil {
		return nil, err
	}
	values, err := w.conflictGroups(cg.Values, "Only one value is allowed, and the sources give several")
	if err != nil {
		return nil, err
	}
	contradictions, err := w.conflictGroups(cg.Contradictions, "One source states it, another denies it")
	if err != nil {
		return nil, err
	}
	asks, err := w.asks(50)
	if err != nil {
		return nil, err
	}
	open, err := w.r.Store().Count(w.ctx, review.Items, review.Asks())
	if err != nil {
		return nil, err
	}
	n := conflictCounts{Values: len(values), Contradictions: len(contradictions), Duplicates: len(cg.Duplicates),
		Schema: len(cg.Schema), Asks: open}
	return conflictPage{Values: values, Contradictions: contradictions, Duplicates: cg.Duplicates, Schema: cg.Schema,
		Asks: asks, Counts: n, Total: n.Values + n.Contradictions + n.Duplicates + n.Schema + n.Asks}, nil
}

// conflictPage is everything in the graph that disagrees with something else.
type conflictPage struct {
	Values         []conflictGroup     `json:"values"`
	Contradictions []conflictGroup     `json:"contradictions"`
	Duplicates     []review.DupPair    `json:"duplicates"`
	Schema         []review.SchemaPair `json:"schema"`
	Asks           []*queueItem        `json:"asks"`
	Counts         conflictCounts      `json:"counts"`
	Total          int                 `json:"total"`
}

// conflictCounts is how many conflicts there are of each kind.
type conflictCounts struct {
	Values         int `json:"values"`
	Contradictions int `json:"contradictions"`
	Duplicates     int `json:"duplicates"`
	Schema         int `json:"schema"`
	Asks           int `json:"asks"`
}

// conflictGroup is facts that cannot all be true, and why.
type conflictGroup struct {
	Why      string                 `json:"why"`
	Subject  *knowledge.EntityView  `json:"subject"`
	Property knowledge.PropertyView `json:"property"`
	Facts    []knowledge.Cited      `json:"facts"`
}

// conflictGroups shows each group of facts, the surest first.
func (w *wb) conflictGroups(groups [][]store.Row, why string) ([]conflictGroup, error) {
	out := []conflictGroup{}
	for _, rows := range groups {
		facts, err := w.cited(rows)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(facts, func(a, b knowledge.Cited) int { return cmp.Compare(b.Confidence, a.Confidence) })
		out = append(out, conflictGroup{Why: why, Subject: facts[0].Subject, Property: facts[0].Property, Facts: facts})
	}
	return out, nil
}

// The calls about review and runs: review tags one by one and in bulk, review
// item decisions, the rules, and the run and document lists.

// deleteSource answers DeleteSource: the source goes, and what rested only on it is retracted.
func (g *API) deleteSource(ctx context.Context, m *knowledgev1.DeleteSourceRequest) (any, error) {
	in, err := g.d.IngestIn(ctx)
	if err != nil {
		return nil, err
	}
	del, err := in.DeleteDocument(ctx, m.GetId(), m.GetReviewer(), "human", m.GetPurge())
	if err != nil {
		return nil, err
	}
	if _, err := g.d.Extraction.Follow(ctx); err != nil {
		return nil, err
	}
	settled, err := g.d.Extraction.Settled(ctx, m.GetId())
	if err != nil {
		return nil, err
	}
	out := basic.Object(settled)
	delete(out, "reopened")
	delete(out, "purged_versions")
	out["documents"] = del.Documents
	if del.PurgedVersions != nil {
		out["purged_versions"] = *del.PurgedVersions + settled.PurgedVersions
	}
	return out, nil
}

// getLearning answers GetLearning: what the Learning screen shows.
func (g *API) getLearning(ctx context.Context, _ *reviewv1.GetLearningRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return r.Overview(ctx)
}

// mayTag refuses tags on a class or a property to whoever may not edit the ontology: such a tag changes it.
func mayTag(ctx context.Context, kind string) error {
	if kind == "class" || kind == "property" {
		return need(ctx, access.OntologyEdit)
	}
	return nil
}

// tag answers Tag.
func (g *API) tag(ctx context.Context, m *reviewv1.TagRequest) (any, error) {
	if err := mayTag(ctx, m.GetKind()); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return r.Tag(ctx, m.GetKind(), m.GetId(), strings.ToUpper(m.GetReview()), m.GetReviewer())
}

// tagMany answers TagMany: each item succeeds or fails on its own.
func (g *API) tagMany(ctx context.Context, m *reviewv1.TagManyRequest) (any, error) {
	for _, it := range m.GetItems() {
		if err := mayTag(ctx, it.GetKind()); err != nil {
			return nil, err
		}
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	done, failed := 0, []map[string]any{}
	for _, it := range m.GetItems() {
		n, f, err := r.TagMany(ctx, []review.TagTarget{{Kind: it.GetKind(), ID: it.GetId()}},
			strings.ToUpper(it.GetReview()), rpc.NameOf(ctx))
		if err != nil {
			return nil, err
		}
		done += n
		for _, x := range f {
			_, msg := classify(errorText(x.Error))
			failed = append(failed, map[string]any{"kind": x.Kind, "id": x.ID, "error": msg})
		}
	}
	return map[string]any{"tagged": done, "failed": failed}, nil
}

// errorText is an error with a fixed message.
type errorText string

// Error returns the message.
func (e errorText) Error() string { return string(e) }

// decideItem answers DecideItem.
func (g *API) decideItem(ctx context.Context, m *reviewv1.DecideItemRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	e := m.GetEdit().AsMap()
	v, hv := e["value"]
	edit := review.EditIn{Fact: knowledge.FactEdit{PropertyID: basic.String(e["property_id"]),
		ObjectID: basic.String(e["object_id"]), Value: v, HasValue: hv,
		AssertionStatus: basic.String(e["assertion_status"])},
		SubjectClass: basic.String(e["subject_class"]), ClassID: basic.String(e["class_id"]),
		ValidTo: basic.String(e["valid_to"])}
	st, res, err := r.DecideItem(ctx, m.GetId(), m.GetAction(), m.GetReviewer(), m.GetReason(), edit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": st}
	maps.Copy(out, res)
	return out, nil
}

// deleteRule answers DeleteRule.
func (g *API) deleteRule(ctx context.Context, m *reviewv1.DeleteRuleRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	ctx = r.Store().Acting(ctx, "human", rpc.NameOf(ctx), "forget a rule", false)
	n, err := r.Store().Update(ctx, review.Rules, expr.Eq("id", m.GetId()), "", store.Row{"active": false})
	if err == nil && n == 0 {
		err = notFoundErr(m.GetId())
	}
	return map[string]any{"deactivated": n}, err
}

// The review queue of the workbench: the open review items, each with what it is about.

// queueItem is one open item. Which of its last fields is set depends on its kind: the fact it is about, the entity
// and the class suggested for it, the text of an operation that was refused, or the two sides of a pair.
type queueItem struct {
	ID         string                `json:"id"`
	Kind       string                `json:"kind"`
	Confidence any                   `json:"confidence"`
	CreatedAt  string                `json:"created_at"`
	Payload    map[string]any        `json:"payload"`
	Fact       *knowledge.Cited      `json:"fact,omitempty"`
	Entity     *knowledge.EntityView `json:"entity,omitempty"`
	Suggested  *labelled             `json:"suggested,omitempty"`
	Text       string                `json:"text,omitempty"`
	Detail     any                   `json:"detail,omitempty"`
}

// duplicatePair is what a duplicate item is about. It is resolved when both names already stand for one entity.
type duplicatePair struct {
	Pair     []duplicateSide `json:"pair"`
	Evidence any             `json:"evidence"`
	Resolved bool            `json:"resolved"`
}

// duplicateSide is one entity of a possible duplicate.
type duplicateSide struct {
	knowledge.EntityView
	Aliases []string `json:"aliases"`
}

// contradictionPair is what a contradiction item is about. A side is nil when its fact is gone.
type contradictionPair struct {
	Newer   *contradictionSide `json:"newer"`
	Older   *contradictionSide `json:"older"`
	Reason  any                `json:"reason"`
	Detail  any                `json:"detail"`
	Note    any                `json:"note"`
	ValidTo any                `json:"valid_to"`
}

// contradictionSide is one fact of a contradiction with its first quotes.
type contradictionSide struct {
	ID              string     `json:"id"`
	Subject         basic.Text `json:"subject"`
	Property        string     `json:"property"`
	Object          any        `json:"object"`
	AssertionStatus string     `json:"assertion_status"`
	ValidFrom       basic.Text `json:"valid_from"`
	ValidTo         basic.Text `json:"valid_to"`
	Locked          bool       `json:"locked"`
	Quotes          []string   `json:"quotes"`
}

// asks lists the first open items that need more than a yes or no about one fact, the most useful first.
func (w *wb) asks(limit int) ([]*queueItem, error) {
	rows, err := w.r.Store().Rows(w.ctx, review.Items, store.Query{Where: review.Asks(),
		Order: []expr.Order{expr.Desc("priority"), expr.Asc("created_at"), expr.Asc("id")}, Limit: limit})
	if err != nil {
		return nil, err
	}
	facts, err := w.queueFacts(rows)
	if err != nil {
		return nil, err
	}
	out := make([]*queueItem, len(rows))
	for i, row := range rows {
		if out[i], err = w.queueItem(row, facts); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// queueFacts reads the facts that items are about.
func (w *wb) queueFacts(items []store.Row) (map[string]*knowledge.Cited, error) {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = store.Str(it, "target_id")
	}
	rows, err := w.factRows(ids)
	if err != nil {
		return nil, err
	}
	cited, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*knowledge.Cited, len(cited))
	for i, f := range cited {
		out[f.ID] = &cited[i]
	}
	return out, nil
}

// queueItem is one open item with what it is about.
func (w *wb) queueItem(i store.Row, facts map[string]*knowledge.Cited) (*queueItem, error) {
	p := store.MapCopy(i, "payload")
	out := &queueItem{ID: store.Str(i, "id"), Kind: store.Str(i, "kind"), Confidence: i["confidence"],
		CreatedAt: store.Str(i, "created_at"), Payload: p}
	target := store.Str(i, "target_id")
	var err error
	switch out.Kind {
	case "retype":
		out.Entity = w.c.Entity(w.c.Resolve(target))
		if c, ok := w.o.Classes[store.Str(p, "suggested")]; ok {
			out.Suggested = &labelled{ID: c.ID, Label: c.Label}
		}
	case "lock_conflict", "planned_conflict":
		out.Text = describeOp(store.Map(p, "op"), w.label)
	case "duplicate":
		out.Detail = w.duplicatePair(p)
	case "contradiction":
		out.Detail, err = w.contradictionPair(p)
	default:
		out.Fact = facts[target]
	}
	return out, err
}

// duplicatePair shows the two entities of a duplicate item.
func (w *wb) duplicatePair(p map[string]any) *duplicatePair {
	out := &duplicatePair{Pair: []duplicateSide{}, Evidence: store.MapCopy(p, "evidence")}
	ids := map[string]bool{}
	for _, id := range store.Strings(p, "pair") {
		if e := w.c.Resolve(id); e != nil {
			ids[store.Str(e, "id")] = true
			out.Pair = append(out.Pair, duplicateSide{EntityView: *w.c.Entity(e), Aliases: aliases(e)})
		}
	}
	out.Resolved = len(ids) < 2
	return out
}

// contradictionPair shows the two facts of a contradiction item.
func (w *wb) contradictionPair(p map[string]any) (*contradictionPair, error) {
	out := &contradictionPair{Reason: p["reason"], Detail: p["detail"], Note: p["note"], ValidTo: p["valid_to"]}
	var err error
	pair := append(store.Strings(p, "pair"), "", "")
	if out.Newer, err = w.contradictionSide(pair[0]); err != nil {
		return nil, err
	}
	out.Older, err = w.contradictionSide(pair[1])
	return out, err
}

// contradictionSide is one fact of a contradiction, nil when it is gone.
func (w *wb) contradictionSide(id string) (*contradictionSide, error) {
	rows, err := w.factRows([]string{id})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	cited, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	f := cited[0]
	out := &contradictionSide{ID: f.ID, Subject: basic.Text(f.SubjectName()), Property: f.Property.Label,
		Object: f.Says(), AssertionStatus: f.AssertionStatus, ValidFrom: f.ValidFrom, ValidTo: f.ValidTo,
		Locked: f.Locked, Quotes: []string{}}
	for _, e := range page(f.Evidence, 0, 2) {
		out.Quotes = append(out.Quotes, e.Quote)
	}
	return out, nil
}

// The curator (review.curator with the heuristic backend's curate): a plain-language edit request becomes a draft
// change set with a diff, applied later as a person's edits.

// lab matches a label, quoted or not.
const lab = `['"]?([\w][\w \-]*?)['"]?`

// curateParts splits a request into commands.
var curateParts = regexp.MustCompile(`(?:;|\.\s+|\band then\b|\bthen\b)`)

// curateRules are the commands the heuristic curator understands, in order, with the op each makes.
var curateRules = []struct {
	re *regexp.Regexp
	op func(m []string) registry.Op
}{
	{regexp.MustCompile(`(?i)^rename ` + lab + ` to ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "rename", "target": m[1], "label": m[2]} }},
	{regexp.MustCompile(`(?i)^merge ` + lab + ` (?:into|with) ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "merge", "source": m[1], "target": m[2]} }},
	{regexp.MustCompile(`(?i)^split ` + lab + ` into (.+)$`), splitOp},
	{regexp.MustCompile(`(?i)^(?:move|put) ` + lab + ` under ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "set_parent", "target": m[1], "parent": m[2]} }},
	{regexp.MustCompile(`(?i)^(?:delete|remove|deprecate|drop) (?:the )?(?:class |property |relation )?` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "deprecate", "target": m[1]} }},
	{regexp.MustCompile(`(?i)^add (?:a )?(?:class|type) ` + lab + `(?: under ` + lab + `)?$`), addClassOp},
	{regexp.MustCompile(`(?i)^(?:pin|lock) ` + lab + `$`),
		func(m []string) registry.Op { return registry.Op{"op": "lock", "target": m[1]} }},
	{regexp.MustCompile(`(?i)^(?:define|describe) ` + lab + ` as (.+)$`),
		func(m []string) registry.Op {
			return registry.Op{"op": "set_definition", "target": m[1], "definition": m[2]}
		}},
}

// splitParts splits the parts of a split command.
var splitParts = regexp.MustCompile(`,| and `)

// splitOp makes a split op.
func splitOp(m []string) registry.Op {
	var into []any
	for _, x := range splitParts.Split(m[2], -1) {
		if x = strings.Trim(x, ` '"`); x != "" {
			into = append(into, map[string]any{"label": x})
		}
	}
	return registry.Op{"op": "split", "source": m[1], "into": into}
}

// addClassOp makes an add_class op.
func addClassOp(m []string) registry.Op {
	var parent any
	if m[2] != "" {
		parent = m[2]
	}
	return registry.Op{"op": "add_class", "label": m[1], "parent": parent}
}

// curate parses simple edit commands, labels are resolved to ids by the caller.
func curate(message string) []registry.Op {
	var ops []registry.Op
	for _, part := range curateParts.Split(message, -1) {
		p := strings.TrimRight(strings.TrimSpace(part), ".")
		if p == "" {
			continue
		}
		for _, r := range curateRules {
			if m := r.re.FindStringSubmatch(p); m != nil {
				ops = append(ops, r.op(m))
				break
			}
		}
	}
	return ops
}

// createDraft answers CreateDraft.
func (g *API) createDraft(ctx context.Context, m *registryv1.CreateDraftRequest) (any, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	draft, problems := resolveDraft(o, curate(m.GetMessage()))
	if len(draft) == 0 {
		if len(problems) == 0 {
			problems = []any{"no edit recognised"}
		}
		return map[string]any{"changeset_id": nil, "ops": []any{}, "problems": problems}, nil
	}
	sim, valid := o.Copy(), []registry.Op{}
	for _, op := range draft {
		if _, err := sim.Apply(op, access.Hand(ctx)); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		valid = append(valid, op)
	}
	cs, err := reg.St.Insert(ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "curator",
		"author": m.GetReviewer(), "base_version": o.VersionString(), "rationale": m.GetMessage(),
		"created_at": store.Now()})
	if err != nil {
		return nil, err
	}
	rows := make([]store.Row, 0, len(valid))
	for i, op := range valid {
		rows = append(rows, store.Row{"changeset_id": cs, "idx": i, "op": op, "status": "proposed", "confidence": 1.0,
			"support": 0, "evidence": []any{}})
	}
	if err := reg.St.InsertMany(ctx, registry.ChangeOps, rows); err != nil {
		return nil, err
	}
	return map[string]any{"changeset_id": cs, "ops": valid, "diff": registry.Diff(o, sim).JSON(),
		"problems": orAny(problems)}, nil
}

// orAny keeps a nil list as an empty one.
func orAny(xs []any) []any {
	if xs == nil {
		return []any{}
	}
	return xs
}

// curatorFields are the op fields that name an element.
var curatorFields = []string{"target", "source", "parent", "a", "b", "domain"}

// resolveDraft turns labels into ids and gives new classes an id. An op naming an unknown element is dropped.
func resolveDraft(o *registry.Ontology, ops []registry.Op) ([]registry.Op, []any) {
	var draft []registry.Op
	var problems []any
	for _, op := range ops {
		ok := true
		for _, f := range curatorFields {
			v, isStr := op[f].(string)
			if !isStr || o.Get(v) != nil {
				continue
			}
			id := findElement(o, v)
			if id == "" {
				problems = append(problems, "unknown element "+basic.Literal(v))
				ok = false
				break
			}
			op[f] = id
		}
		if !ok {
			continue
		}
		if op["op"] == "add_class" {
			op["id"] = textutil.NewID("cls")
		}
		into, _ := op["into"].([]any)
		for _, p := range into {
			if m, ok := p.(map[string]any); ok && m["id"] == nil {
				m["id"] = textutil.NewID("cls")
			}
		}
		draft = append(draft, op)
	}
	return draft, problems
}

// findElement finds a class, else a property, by label.
func findElement(o *registry.Ontology, label string) string {
	if c := o.FindClass(label); c != nil {
		return c.ID
	}
	if p := o.FindProperty(label, ""); p != nil {
		return p.ID
	}
	return ""
}

// takeDraft marks a curator's draft as accepted, so that it is applied once whoever else asks, and returns its ops. An
// unknown one is a 404, and what is not a draft waiting to be applied a 409.
func takeDraft(ctx context.Context, reg *registry.Store, id string) ([]store.Row, error) {
	cs, err := reg.St.Get(ctx, registry.ChangeSets, id)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return nil, notFoundErr(id)
	}
	if store.Str(cs, "kind") != "curator" {
		return nil, fault.Conflict("this change set is not a draft of the curator")
	}
	if s := store.Str(cs, "status"); s != "proposed" {
		return nil, fault.Conflict("this draft is already %s", s)
	}
	rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.And(expr.Eq("changeset_id", id),
		expr.Eq("status", "proposed")), Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fault.Conflict("this draft has nothing to apply")
	}
	n, err := reg.St.Update(ctx, registry.ChangeSets, expr.And(expr.Eq("id", id), expr.Eq("status", "proposed")), "",
		store.Row{"status": "accepted", "decided_at": store.Now()})
	if err == nil && n == 0 {
		err = fault.Conflict("somebody else is applying this draft")
	}
	return rows, err
}

// applyDraft answers ApplyDraft: the draft's ops apply as a person's edits, all of it or nothing.
func (g *API) applyDraft(ctx context.Context, m *registryv1.ApplyDraftRequest) (any, error) {
	var out map[string]any
	err := g.d.Together(ctx, func(ctx context.Context) (err error) {
		out, err = g.draftApplied(ctx, m.GetId(), m.GetReviewer())
		return err
	})
	return out, err
}

// draftApplied applies the ops of a draft and brings the knowledge graph in line with them.
func (g *API) draftApplied(ctx context.Context, id, who string) (map[string]any, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := takeDraft(ctx, reg, id)
	if err != nil {
		return nil, err
	}
	ops := make([]registry.Op, 0, len(rows))
	for _, r := range rows {
		if err := review.MovesLater(store.Map(r, "op")); err != nil {
			return nil, err
		}
		ops = append(ops, store.Map(r, "op"))
	}
	applied, failed, version, err := reg.ApplyOps(ctx, ops, "human", who, id)
	if err != nil {
		return nil, err
	}
	bad := map[int]bool{}
	for _, f := range failed {
		bad[f.Index] = true
	}
	for i, r := range rows {
		s := map[bool]string{true: "skipped", false: "accepted"}[bad[i]]
		where := expr.Eq("id", r["id"])
		if _, err := reg.St.Update(ctx, registry.ChangeOps, where, "", store.Row{"status": s}); err != nil {
			return nil, err
		}
	}
	vals := store.Row{"status": "rejected"}
	if len(applied) > 0 {
		vals = store.Row{"version_after": version}
	}
	if _, err := reg.St.Update(ctx, registry.ChangeSets, expr.Eq("id", id), "", vals); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	mig, err := r.Migrate(ctx, applied, who)
	if err != nil {
		return nil, err
	}
	return map[string]any{"applied": len(applied), "version": version, "failed": review.Refusals(failed),
		"migration": mig}, nil
}

// The calls about the suggestions agents make: the list a person reads,
// and the person's yes or no. Agents make them with
// the agent tools suggest_fact and report_wrong_answer.

// listSuggestions answers ListSuggestions.
func (g *API) listSuggestions(ctx context.Context, m *reviewv1.ListSuggestionsRequest) (any, error) {
	offset := int(m.GetOffset())
	limit := cmp.Or(int(m.GetLimit()), 20)
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	l, err := r.SuggestionsList(ctx, cmp.Or(m.GetState(), "open"), offset, limit)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// decideSuggestion answers DecideSuggestion.
func (g *API) decideSuggestion(ctx context.Context, m *reviewv1.DecideSuggestionRequest) (any, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	status, fact, err := r.DecideSuggestion(ctx, m.GetId(), m.GetAction(), m.GetNote(), m.GetReviewer())
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": status, "fact_id": basic.OrNil(fact)}, nil
}

// The calls about changes agents made over MCP: the list, and taking one back. Also how a change that a person makes
// in the workbench is kept, so that the screen can offer to undo it.

// undoHeader asks a call to keep what it changes, with any value. The answer names the change under the same header.
const undoHeader = "x-argus-undo"

// listAgentChanges answers ListAgentChanges.
func (g *API) listAgentChanges(ctx context.Context, m *reviewv1.ListAgentChangesRequest) (any, error) {
	limit := cmp.Or(int(m.GetLimit()), 20)
	items, err := g.d.AgentChanges(ctx, m.GetBy(), min(max(limit, 1), 200))
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": items}, nil
}

// undoRights is the right that undoing a change to a kind of thing needs. Any other kind needs review.decide.
var undoRights = map[string]string{"class": access.OntologyEdit, "property": access.OntologyEdit,
	"change_sets": access.OntologyEdit, "change_ops": access.OntologyEdit, "team_owners": access.OntologyEdit,
	"alignments": access.OntologyEdit, ruleKind: access.OntologyEdit,
	"team_comments": access.OntologyRead, "team_views": access.OntologyRead,
	"team_proposals": access.OntologyRead, "watches": access.OntologyRead}

// ruleKind is the kind of the rules that the agents follow.
const ruleKind = "rules"

// teaching are the kinds of thing that a reviewer decides about. Such a decision also writes the rule that the agents
// learn from it, which goes back with it and needs no right of its own.
var teaching = []string{"assertions", "entities", "review_items"}

// undoNeeds is every right that undoing a change takes: those of making it. What whoever may read may change, such as a
// comment, they may only take back when the change is their own. Anybody else needs review.decide.
func undoNeeds(ch *core.AgentChange, caller string) []string {
	learned := slices.ContainsFunc(ch.Kinds, func(k string) bool { return slices.Contains(teaching, k) })
	var out []string
	for _, k := range ch.Kinds {
		need := cmp.Or(undoRights[k], access.ReviewDecide)
		if k == ruleKind && learned {
			need = access.ReviewDecide
		}
		if need == access.OntologyRead && ch.By != caller {
			need = access.ReviewDecide
		}
		if !slices.Contains(out, need) {
			out = append(out, need)
		}
	}
	return out
}

// undoAgentChange answers UndoAgentChange.
func (g *API) undoAgentChange(ctx context.Context, m *reviewv1.UndoAgentChangeRequest) (any, error) {
	ch, err := g.d.AgentChange(ctx, m.GetId())
	if errors.Is(err, core.ErrNoChange) {
		return nil, fault.NotFound("%s", err.Error())
	}
	if err != nil {
		return nil, err
	}
	for _, action := range undoNeeds(ch, m.GetReviewer()) {
		if err := need(ctx, action); err != nil {
			return nil, err
		}
	}
	if ch.UndoneBy != "" {
		return nil, fault.Conflict("%s was undone already, by %s", ch.ID, ch.UndoneBy)
	}
	if m.GetForce() && access.ByAgent(ctx) {
		return nil, fault.Forbidden("%s", access.OnlyPerson)
	}
	err = g.d.Undo(ctx, ch, m.GetReviewer(), m.GetForce())
	if later, ok := errors.AsType[*store.MovedOn](err); ok {
		return nil, fault.Conflict("%s. Look at it first. With force the undo goes over that change too",
			later.Error())
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"undone": ch.ID, "summary": ch.Summary}, nil
}

// The calls about the samples: what there is to load, loading one into a namespace of its own, and deleting it.

// sampleOut is one sample a person can load, with the namespace it is in once it was.
type sampleOut struct {
	ID        string           `json:"id"`
	Title     string           `json:"title"`
	Summary   string           `json:"summary"`
	About     string           `json:"about"`
	Sources   int              `json:"sources"`
	Namespace string           `json:"namespace,omitempty"`
	State     namespaces.State `json:"state,omitempty"`
	Error     string           `json:"error,omitempty"`
}

// currentSample is the sample that the request's namespace was made from, with its tour.
type currentSample struct {
	ID       string            `json:"id"`
	Title    string            `json:"title"`
	LoadedAt string            `json:"loaded_at"`
	Tour     []core.SampleStep `json:"tour"`
}

// samplesOut answers what can be loaded and what the namespace of the request is.
type samplesOut struct {
	Samples []sampleOut    `json:"samples"`
	Current *currentSample `json:"current"`
}

// listSamples answers ListSamples.
func (g *API) listSamples(ctx context.Context, _ *namespacesv1.ListSamplesRequest) (any, error) {
	return g.samplesAnswer(ctx)
}

// samplesAnswer lists the samples with the namespaces they are in.
func (g *API) samplesAnswer(ctx context.Context) (*samplesOut, error) {
	sc := scope.Of(ctx)
	list, err := g.d.Namespaces.List(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	out := &samplesOut{Samples: []sampleOut{}}
	for _, s := range core.Samples() {
		x := sampleOut{ID: s.ID, Title: s.Title, Summary: s.Summary, About: s.About, Sources: len(s.Sources)}
		for _, n := range list {
			if n.Sample != s.ID {
				continue
			}
			if n.State != namespaces.Leaving {
				x.Namespace, x.State, x.Error = n.Name, n.State, n.Error
			}
			if n.Name == sc.Namespace && (n.State == namespaces.Ready || n.State == namespaces.Leaving) {
				out.Current = &currentSample{ID: s.ID, Title: s.Title, LoadedAt: n.CreatedAt, Tour: s.Tour}
			}
		}
		out.Samples = append(out.Samples, x)
	}
	return out, nil
}

// loadSample answers LoadSample: it starts filling a namespace of its own with a sample. One that is there
// already is not loaded twice.
func (g *API) loadSample(ctx context.Context, m *namespacesv1.LoadSampleRequest) (any, error) {
	s := core.FindSample(m.GetId())
	if s == nil {
		return nil, fault.NotFound("there is no sample %q", m.GetId())
	}
	if _, err := g.d.Namespaces.LoadSample(ctx, scope.Of(ctx).Tenant, s.ID, s.Title, rpc.NameOf(ctx)); err != nil {
		return nil, err
	}
	v, err := g.samplesAnswer(ctx)
	return v, err
}

// removeSample answers RemoveSample: it deletes the namespace of the request, the one whose rights were checked,
// with everything in it. Only a sample can be deleted.
func (g *API) removeSample(ctx context.Context, _ *namespacesv1.RemoveSampleRequest) (any, error) {
	if err := g.d.Namespaces.RemoveSample(ctx, scope.Of(ctx), rpc.NameOf(ctx)); err != nil {
		return nil, err
	}
	return g.samplesAnswer(ctx)
}
