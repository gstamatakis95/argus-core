// The team routes of the workbench (team.py), the part the screens need to work: who you are, presence, the
// member list, the marks beside list items, discussion threads, assignment, owners and the inbox.

package rest

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// teamRoutes registers the team routes.
func (g *API) teamRoutes() {
	g.handle("GET /ui/team/me", g.me)
	g.handle("POST /ui/team/pulse", g.pulse)
	g.handle("GET /ui/team/members", g.members)
	g.handle("GET /ui/team/marks", g.marks)
	g.handle("GET /ui/team/comments", g.threads)
	g.handle("POST /ui/team/comments", g.comment)
	g.handle("POST /ui/team/comments/{id}/resolve", g.resolve)
	g.handle("POST /ui/team/assign", g.assign)
	g.handle("POST /ui/team/assign/{id}/done", g.finish)
	g.handle("POST /ui/team/owners", g.owner)
	g.handle("GET /ui/team/inbox", g.inbox)
	g.handle("POST /ui/team/notifications/read", g.read)
}

// accessMode is open (people say who they are) or members (a personal token is required).
func accessMode() string {
	if strings.ToLower(config.Get("ACCESS", "open")) == "members" {
		return "members"
	}
	return "open"
}

// OpenMode tells whether people say who they are and nobody signs in.
func OpenMode() bool { return accessMode() == "open" }

// me answers GET /ui/team/me.
func (g *API) me(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return meOf(c, r, c.actor())
}

// meOf is who the actor is, their role and what it allows, and the active members.
func meOf(c *call, r *review.Review, actor string) (*whoami, error) {
	m, err := r.Member(c.ctx, actor)
	if err != nil {
		return nil, err
	}
	all, err := r.Members(c.ctx)
	if err != nil {
		return nil, err
	}
	mode := accessMode()
	role, name := "steward", actor
	switch {
	case m != nil:
		role, name = store.Str(m, "role"), store.Str(m, "name")
	case len(all) == 0:
		role = "admin"
	case mode == "members":
		role = "viewer"
	}
	rank := review.Rank(role)
	out := &whoami{Name: name, Member: m != nil, Role: role, Mode: mode, Setup: len(all) == 0, Members: []memberName{},
		Can: rights{Curate: rank >= 1, Steward: rank >= 2, Admin: rank >= 3}}
	for _, x := range review.Roles {
		out.Roles = append(out.Roles, roleHelp{ID: x, Help: review.RoleHelp[x]})
	}
	for _, x := range all {
		if store.Bool(x, "active") {
			out.Members = append(out.Members, memberName{Name: store.Str(x, "name"), Role: store.Str(x, "role")})
		}
	}
	return out, nil
}

// whoami is the caller as the team sees them.
type whoami struct {
	Name    string       `json:"name"`
	Member  bool         `json:"member"`
	Role    string       `json:"role"`
	Mode    string       `json:"mode"`
	Setup   bool         `json:"setup"`
	Roles   []roleHelp   `json:"roles"`
	Can     rights       `json:"can"`
	Members []memberName `json:"members"`
}

// roleHelp is a role and what it may do.
type roleHelp struct {
	ID   string `json:"id"`
	Help string `json:"help"`
}

// rights is what a role allows.
type rights struct {
	Curate  bool `json:"curate"`
	Steward bool `json:"steward"`
	Admin   bool `json:"admin"`
}

// memberName is a member in a list to pick from.
type memberName struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// pulse answers POST /ui/team/pulse: the actor is here, who else is, and how much is unread.
func (g *API) pulse(c *call) (any, error) {
	var body struct {
		Route string `json:"route"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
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
	if m != nil && store.ViewOf(c.ctx) == nil {
		route := []rune(body.Route)
		if _, err := r.Store().Update(c.ctx, review.Members, expr.Eq("id", m["id"]), "", store.Row{
			"last_seen": store.Now(), "last_route": string(route[:min(len(route), 200)])}); err != nil {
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
	recent := time.Now().UTC().Add(-40*time.Second).Format("2006-01-02T15:04:05.000") + "+00:00"
	all, err := r.Members(c.ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range all {
		if store.Str(x, "last_seen") > recent && store.Str(x, "name") != actor {
			out = append(out, map[string]any{"name": x["name"], "route": store.Str(x, "last_route")})
		}
	}
	return out, nil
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
	fresh := time.Now().UTC().Add(-90*time.Second).Format("2006-01-02T15:04:05.000") + "+00:00"
	out := []map[string]any{}
	for _, m := range all {
		n := store.Str(m, "name")
		out = append(out, map[string]any{"id": m["id"], "name": n, "email": m["email"], "role": m["role"],
			"active": store.Bool(m, "active"), "last_seen": m["last_seen"],
			"online": store.Str(m, "last_seen") > fresh, "changes_7d": done[n], "comments_7d": said[n],
			"assigned": assigned[n], "owns": list(owned[n])})
	}
	return out, nil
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
				Author: store.Str(cm, "author"), Mentions: list(store.Strings(cm, "mentions")),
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
		"mentions": list(strList(row["mentions"]))}}, nil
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
