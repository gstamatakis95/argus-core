// The team routes of the workbench (team.py), the part the screens need to work: who you are, presence, the
// member list, the marks beside list items, discussion threads, assignment, owners and the inbox.

package rest

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// pulseRoute is where the workbench says every few seconds which screen is open. In a namespace that nobody made it
// counts as a look, and leaves nothing.
const pulseRoute = "POST /ui/team/pulse"

// teamRoutes registers the team routes.
func (g *API) teamRoutes() {
	g.handle("GET /ui/team/me", access.WorkspaceRead, g.me)
	g.handle(pulseRoute, access.OntologyRead, g.pulse)
	g.handle("GET /ui/team/members", access.OntologyRead, g.members)
	g.handle("GET /ui/team/marks", access.OntologyRead, g.marks)
	g.handle("GET /ui/team/comments", access.OntologyRead, g.threads)
	g.handle("POST /ui/team/comments", access.OntologyRead, g.comment)
	g.handle("POST /ui/team/comments/{id}/resolve", access.OntologyRead, g.resolve)
	g.handle("POST /ui/team/assign", access.ReviewDecide, g.assign)
	g.handle("POST /ui/team/assign/{id}/done", access.ReviewDecide, g.finish)
	g.handle("POST /ui/team/owners", access.OntologyEdit, g.owner)
	g.handle("GET /ui/team/inbox", access.OntologyRead, g.inbox)
	g.handle("POST /ui/team/notifications/read", access.OntologyRead, g.read)
}

// me answers GET /ui/team/me.
func (g *API) me(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return g.meOf(c, r)
}

// meOf is who the caller is, their role and what it allows, the team, and the names of those a sample made up.
func (g *API) meOf(c *call, r *review.Review) (*whoami, error) {
	team, err := r.Members(c.ctx)
	if err != nil {
		return nil, err
	}
	may, err := g.Guard.Access.Rights(c.ctx, c.who, scope.Of(c.ctx).Namespace)
	if err != nil {
		return nil, err
	}
	out := &whoami{Name: c.actor(), Mode: "open", Tenant: c.who.Tenant,
		Space: scope.Of(c.ctx).Namespace, Members: []memberName{}, Samples: []string{}, Rights: basic.OrEmpty(may),
		Can: rights{Curate: slices.Contains(may, access.ReviewDecide),
			Steward: slices.Contains(may, access.OntologyEdit), Admin: slices.Contains(may, access.MembersManage)}}
	if c.who.Signed {
		out.Mode = "members"
	}
	if c.who.All {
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
	out.Agents, err = r.Agents(c.ctx)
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

// pulse answers POST /ui/team/pulse: the actor is here, who else is, and how much is unread. The route becomes a link
// on the screens of the others, so only an address inside the workbench is taken.
func (g *API) pulse(c *call) (any, error) {
	var body struct {
		Route string `json:"route"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	if body.Route != "" && !strings.HasPrefix(body.Route, "#/") {
		return nil, status(http.StatusUnprocessableEntity, "route must be a screen of the workbench, such as #/facts")
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	actor := c.actor()
	m, err := r.Member(c.ctx, actor)
	if err != nil {
		return nil, err
	}
	if m != nil && store.ViewOf(c.ctx) == nil && !scope.Visiting(c.ctx) {
		if err := r.Seen(c.ctx, m.Name, body.Route); err != nil {
			return nil, err
		}
	}
	here, err := g.here(c, r, actor)
	if err != nil {
		return nil, err
	}
	unread, err := r.Store().Count(c.ctx, review.Notifications, expr.And(expr.Eq("member", actor),
		expr.Eq("read", false)))
	if err != nil {
		return nil, err
	}
	stamp, err := g.stamp(c, r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"now": store.Now(), "stamp": stamp, "here": here, "unread": unread}, nil
}

// here lists the other members seen in the last forty seconds.
func (g *API) here(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	recent := ago(40 * time.Second)
	team, err := r.Members(c.ctx)
	if err != nil {
		return nil, err
	}
	seen, err := r.Sightings(c.ctx)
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
func (g *API) stamp(c *call, r *review.Review) (string, error) {
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return "", err
	}
	seq, err := k.Store().Aggregate(c.ctx, knowledge.Oplog, nil, store.Agg{Fn: "max", Col: "seq"})
	if err != nil {
		return "", err
	}
	tag, err := r.Store().Aggregate(c.ctx, review.ReviewTags, nil, store.Agg{Fn: "max", Col: "at"})
	if err != nil {
		return "", err
	}
	ev, err := r.Store().Count(c.ctx, review.Events, nil)
	if err != nil {
		return "", err
	}
	cm, err := r.Store().Count(c.ctx, review.Comments, nil)
	if err != nil {
		return "", err
	}
	t := []rune(loose.String(tag[0]))
	return loose.Show(cmp.Or(seq[0], any(0))) + "." + loose.Show(ev) + "." + loose.Show(cm) + "." +
		string(t[max(0, len(t)-12):]), nil
}

// members answers GET /ui/team/members.
func (g *API) members(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	all, err := r.Members(c.ctx)
	if err != nil {
		return nil, err
	}
	open, err := r.OpenAssignments(c.ctx)
	if err != nil {
		return nil, err
	}
	assigned := map[string]int{}
	for _, a := range open {
		assigned[store.Str(a, "assignee")]++
	}
	owned, err := ownedBy(c, r, o)
	if err != nil {
		return nil, err
	}
	done, said, err := g.weekCounts(c, r)
	if err != nil {
		return nil, err
	}
	seen, err := r.Sightings(c.ctx)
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
func ownedBy(c *call, r *review.Review, o *registry.Ontology) (map[string][]labelled, error) {
	rows, err := r.Store().Rows(c.ctx, review.Owners, store.Query{})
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

// marks answers GET /ui/team/marks: open threads, comments, assignee and owner of every item.
func (g *API) marks(c *call) (any, error) {
	return g.marksOf(c)
}

// marksOf reads the marks by item. An item without one has no entry.
func (g *API) marksOf(c *call) (map[string]*mark, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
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
	cs, err := r.Store().Rows(c.ctx, review.Comments, store.Query{})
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
	open, err := r.OpenAssignments(c.ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range slices.Backward(open) {
		at(store.Str(o, "target_id")).Assignee = store.Str(o, "assignee")
	}
	own, err := r.OwnerMap(c.ctx, o)
	if err != nil {
		return nil, err
	}
	for id, w := range own {
		at(id).Owner = w
	}
	return out, nil
}

// threads answers GET /ui/team/comments.
func (g *API) threads(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	ts, err := r.Threads(c.ctx, c.q("target_id", ""))
	if err != nil {
		return nil, err
	}
	out := []threadView{}
	for _, t := range ts {
		x := threadView{ID: t.ID, Resolved: t.Resolved, ResolvedBy: loose.Text(t.ResolvedBy), Comments: []commentView{}}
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
	ResolvedBy loose.Text    `json:"resolved_by"`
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

// comment answers POST /ui/team/comments.
func (g *API) comment(c *call) (any, error) {
	var body struct {
		TargetKind string `json:"target_kind"`
		TargetID   string `json:"target_id"`
		Body       string `json:"body"`
		ThreadID   string `json:"thread_id"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.Comment(c.ctx, body.TargetKind, body.TargetID, body.Body, body.ThreadID, c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: 201, JSON: map[string]any{"id": row["id"], "thread_id": row["thread_id"],
		"mentions": basic.OrEmpty(strList(row["mentions"]))}}, nil
}

// resolve answers POST /ui/team/comments/{id}/resolve.
func (g *API) resolve(c *call) (any, error) {
	body := struct {
		Resolved bool `json:"resolved"`
	}{Resolved: true}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.Resolve(c.ctx, c.path("id"), body.Resolved, c.actor()); err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "resolved": body.Resolved}, nil
}

// assign answers POST /ui/team/assign.
func (g *API) assign(c *call) (any, error) {
	var body struct {
		Items    []map[string]string `json:"items"`
		Assignee *string             `json:"assignee"`
		Note     string              `json:"note"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	var targets []review.TagTarget
	for _, it := range body.Items {
		targets = append(targets, review.TagTarget{Kind: it["kind"], ID: it["id"]})
	}
	who := ""
	if body.Assignee != nil {
		who = *body.Assignee
	}
	n, err := r.Assign(c.ctx, targets, who, body.Note, c.actor())
	if err != nil {
		return nil, err
	}
	var assignee any
	if body.Assignee != nil {
		assignee = *body.Assignee
	}
	return map[string]any{"assigned": n, "assignee": assignee}, nil
}

// finish answers POST /ui/team/assign/{id}/done.
func (g *API) finish(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	n, err := r.Finish(c.ctx, c.path("id"))
	return map[string]any{"done": n}, err
}

// owner answers POST /ui/team/owners.
func (g *API) owner(c *call) (any, error) {
	var body struct {
		TargetID string  `json:"target_id"`
		Owner    *string `json:"owner"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	who := ""
	if body.Owner != nil {
		who = *body.Owner
	}
	if err := r.SetOwner(c.ctx, body.TargetID, who, c.actor()); err != nil {
		return nil, err
	}
	var o any
	if body.Owner != nil {
		o = who
	}
	return map[string]any{"target_id": body.TargetID, "owner": o}, nil
}

// read answers POST /ui/team/notifications/read.
func (g *API) read(c *call) (any, error) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	where := []expr.Expr{expr.Eq("member", c.actor()), expr.Eq("read", false)}
	if len(body.IDs) > 0 {
		where = append(where, expr.In("id", body.IDs...))
	}
	n, err := r.Store().Update(c.ctx, review.Notifications, expr.And(where...), "", store.Row{"read": true})
	return map[string]any{"read": n}, err
}
