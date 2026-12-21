// The team routes of the workbench (team.py), the part the screens need to work: who you are, presence, the
// member list, the marks beside list items, discussion threads, assignment, owners and the inbox.

package gateway

import (
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// teamRoutes registers the team routes.
func (g *Gateway) teamRoutes() {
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

// me answers GET /ui/team/me.
func (g *Gateway) me(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	return meOf(c, r, c.actor())
}

// meOf is who the actor is, their role and what it allows, and the active members.
func meOf(c *call, r *review.Review, actor string) (map[string]any, error) {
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
	roles := []map[string]any{}
	for _, x := range review.Roles {
		roles = append(roles, map[string]any{"id": x, "help": review.RoleHelp[x]})
	}
	members := []map[string]any{}
	for _, x := range all {
		if store.Bool(x, "active") {
			members = append(members, map[string]any{"name": x["name"], "role": x["role"]})
		}
	}
	rank := review.Rank(role)
	return map[string]any{"name": name, "member": m != nil, "role": role, "mode": mode, "setup": len(all) == 0,
		"roles": roles, "can": map[string]any{"curate": rank >= 1, "steward": rank >= 2, "admin": rank >= 3},
		"members": members}, nil
}

// pulse answers POST /ui/team/pulse: the actor is here; who else is, and how much is unread.
func (g *Gateway) pulse(c *call) (any, error) {
	var body struct {
		Route string `json:"route"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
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
func (g *Gateway) here(c *call, r *review.Review, actor string) ([]map[string]any, error) {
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
func (g *Gateway) stamp(c *call, r *review.Review) (string, error) {
	k, err := g.D.K(c.ctx)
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
	t := []rune(pyStrOr(tag[0]))
	return pyStr(firstOr(seq[0], 0)) + "." + pyStr(ev) + "." + pyStr(cm) + "." + string(t[max(0, len(t)-12):]), nil
}

// members answers GET /ui/team/members.
func (g *Gateway) members(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.D.Reg(c.ctx)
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
	fresh := time.Now().UTC().Add(-90*time.Second).Format("2006-01-02T15:04:05.000") + "+00:00"
	out := []map[string]any{}
	for _, m := range all {
		n := store.Str(m, "name")
		out = append(out, map[string]any{"id": m["id"], "name": n, "email": m["email"], "role": m["role"],
			"active": store.Bool(m, "active"), "last_seen": m["last_seen"],
			"online": store.Str(m, "last_seen") > fresh, "changes_7d": 0, "comments_7d": 0,
			"assigned": assigned[n], "owns": orEmpty(owned[n])})
	}
	return out, nil
}

// ownedBy lists the accepted classes and properties each member owns directly, by label.
func ownedBy(c *call, r *review.Review, o *registry.Ontology) (map[string][]map[string]any, error) {
	rows, err := r.Store().Rows(c.ctx, review.Owners, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string][]map[string]any{}
	for _, row := range rows {
		id := store.Str(row, "target_id")
		who := store.Str(row, "owner")
		if cl, ok := o.Classes[id]; ok && cl.Status == "accepted" {
			out[who] = append(out[who], map[string]any{"id": id, "label": cl.Label})
		} else if p, ok := o.Properties[id]; ok && p.Status == "accepted" {
			out[who] = append(out[who], map[string]any{"id": id, "label": p.Label})
		}
	}
	for k, v := range out {
		sortByLabel(v)
		out[k] = v
	}
	return out, nil
}

// sortByLabel orders items by their label.
func sortByLabel(v []map[string]any) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && str(v[j]["label"]) < str(v[j-1]["label"]); j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// marks answers GET /ui/team/marks: open threads, comments, assignee and owner of every item.
func (g *Gateway) marks(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.D.Reg(c.ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(c.ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	at := func(id string) map[string]any {
		if out[id] == nil {
			out[id] = map[string]any{}
		}
		return out[id]
	}
	cs, err := r.Store().Rows(c.ctx, review.Comments, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, cm := range cs {
		m := at(store.Str(cm, "target_id"))
		m["n"] = intOr(m["n"]) + 1
		if store.Str(cm, "id") == store.Str(cm, "thread_id") && !store.Bool(cm, "resolved") {
			m["open"] = intOr(m["open"]) + 1
		}
	}
	open, err := r.OpenAssignments(c.ctx)
	if err != nil {
		return nil, err
	}
	for i := len(open) - 1; i >= 0; i-- {
		at(store.Str(open[i], "target_id"))["assignee"] = open[i]["assignee"]
	}
	own, err := r.OwnerMap(c.ctx, o)
	if err != nil {
		return nil, err
	}
	for id, w := range own {
		at(id)["owner"] = w
	}
	return out, nil
}

// intOr reads an int, 0 when unset.
func intOr(v any) int {
	n, _ := v.(int)
	return n
}

// threads answers GET /ui/team/comments.
func (g *Gateway) threads(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	ts, err := r.Threads(c.ctx, c.q("target_id", ""))
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, t := range ts {
		var cs []map[string]any
		for _, cm := range t.Comments {
			cs = append(cs, map[string]any{"id": cm["id"], "body": cm["body"], "author": cm["author"],
				"mentions": orStrings(cm["mentions"]), "created_at": cm["created_at"]})
		}
		out = append(out, map[string]any{"id": t.ID, "resolved": t.Resolved, "resolved_by": nilIfEmpty(t.ResolvedBy),
			"comments": orEmpty(cs)})
	}
	return out, nil
}

// comment answers POST /ui/team/comments.
func (g *Gateway) comment(c *call) (any, error) {
	var body struct {
		TargetKind string `json:"target_kind"`
		TargetID   string `json:"target_id"`
		Body       string `json:"body"`
		ThreadID   string `json:"thread_id"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.Comment(c.ctx, body.TargetKind, body.TargetID, body.Body, body.ThreadID, c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: 201, JSON: map[string]any{"id": row["id"], "thread_id": row["thread_id"],
		"mentions": orStrings(row["mentions"])}}, nil
}

// resolve answers POST /ui/team/comments/{id}/resolve.
func (g *Gateway) resolve(c *call) (any, error) {
	body := struct {
		Resolved bool `json:"resolved"`
	}{Resolved: true}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.Resolve(c.ctx, c.path("id"), body.Resolved, c.actor()); err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "resolved": body.Resolved}, nil
}

// assign answers POST /ui/team/assign.
func (g *Gateway) assign(c *call) (any, error) {
	var body struct {
		Items    []map[string]string `json:"items"`
		Assignee *string             `json:"assignee"`
		Note     string              `json:"note"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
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
func (g *Gateway) finish(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	n, err := r.Finish(c.ctx, c.path("id"))
	return map[string]any{"done": n}, err
}

// owner answers POST /ui/team/owners.
func (g *Gateway) owner(c *call) (any, error) {
	var body struct {
		TargetID string  `json:"target_id"`
		Owner    *string `json:"owner"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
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

// inbox answers GET /ui/team/inbox: the actor's notifications and assigned work. Owned classes, discussions and
// proposals are not ported yet and come back empty.
func (g *Gateway) inbox(c *call) (any, error) {
	r, err := g.D.R(c.ctx)
	if err != nil {
		return nil, err
	}
	actor := c.actor()
	notes, err := r.Notifications(c.ctx, actor)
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
		shown = append(shown, withScope(c.ctx, n))
	}
	open, err := r.OpenAssignments(c.ctx)
	if err != nil {
		return nil, err
	}
	work := []map[string]any{}
	for _, a := range open {
		if store.Str(a, "assignee") == actor {
			work = append(work, map[string]any{"id": a["id"], "target_kind": a["target_kind"],
				"target_id": a["target_id"], "label": a["target_id"], "link": "", "note": a["note"],
				"by": a["assigned_by"], "at": a["created_at"]})
		}
	}
	return map[string]any{"notifications": shown, "unread": unread, "assigned": work, "owned": []any{},
		"discussions": []any{}, "proposals": []any{}}, nil
}

// read answers POST /ui/team/notifications/read.
func (g *Gateway) read(c *call) (any, error) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.D.R(c.ctx)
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
