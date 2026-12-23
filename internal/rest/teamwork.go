// The rest of the team routes (team.py): the work queue, the conflicts screen, quality, saved views, the
// glossary, discussions in one place, the full inbox and managing people.

package rest

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// teamWorkRoutes registers the team routes beyond the basics.
func (g *API) teamWorkRoutes() {
	g.handle("POST /ui/team/members", g.addMember)
	g.handle("PATCH /ui/team/members/{id}", g.patchMember)
	g.handle("POST /ui/team/members/{id}/token", g.rotateToken)
	g.handle("GET /ui/team/discussions", g.discussionsRoute)
	g.handle("GET /ui/team/activity", g.activity)
	g.handle("GET /ui/team/queue", g.teamQueue)
	g.handle("GET /ui/team/conflicts", g.conflicts)
	g.handle("GET /ui/team/compare", g.compare)
	g.handle("GET /ui/team/quality", g.quality)
	g.handle("GET /ui/team/views", g.views)
	g.handle("POST /ui/team/views", g.saveView)
	g.handle("DELETE /ui/team/views/{id}", g.deleteView)
	g.handle("GET /ui/team/proposals", g.proposals)
	g.handle("POST /ui/team/proposals/draft", g.draft)
	g.handle("POST /ui/team/proposals", g.propose)
	g.handle("GET /ui/team/proposals/{id}", g.proposal)
	g.handle("POST /ui/team/proposals/{id}/vote", g.vote)
	g.handle("POST /ui/team/proposals/{id}/{action}", g.decideProposal)
	g.handle("GET /ui/team/glossary", g.glossary)
	g.handle("GET /ui/team/export/{what}", g.exportList)
}

// describer names targets for one request, documents included.
type describer struct {
	c *call
	g *API
	f func(kind, id string) (string, string, error)
}

// newDescriber reads the graph once for naming targets.
func (g *API) newDescriber(c *call, r *review.Review) (*describer, error) {
	f, err := r.Describer(c.ctx)
	if err != nil {
		return nil, err
	}
	return &describer{c: c, g: g, f: f}, nil
}

// of is the label and link of a target.
func (d *describer) of(kind, id string) (string, string, error) {
	if kind != "document" {
		return d.f(kind, id)
	}
	docs, err := d.g.d.Docs.Documents(d.c.ctx, []string{id})
	if doc, ok := docs[id]; ok {
		return doc.Name(), "#/sources/" + id, err
	}
	return id, "#/sources/" + id, err
}

// addMember answers POST /ui/team/members.
func (g *API) addMember(c *call) (any, error) {
	body := struct {
		Name  string `json:"name"`
		Role  string `json:"role"`
		Email string `json:"email"`
	}{Role: "curator"}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	m, err := r.AddMember(c.ctx, body.Name, body.Role, body.Email, c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": m["id"], "name": m["name"], "role": m["role"],
		"token": m["token"]}}, nil
}

// patchMember answers PATCH /ui/team/members/{id}.
func (g *API) patchMember(c *call) (any, error) {
	var body review.MemberPatch
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	if _, err := r.PatchMember(c.ctx, c.path("id"), body, c.actor()); err != nil {
		return nil, err
	}
	out := map[string]any{"id": c.path("id")}
	if body.Role != nil {
		out["role"] = *body.Role
	}
	if body.Active != nil {
		out["active"] = *body.Active
	}
	if body.Email != nil {
		out["email"] = *body.Email
	}
	return out, nil
}

// rotateToken answers POST /ui/team/members/{id}/token.
func (g *API) rotateToken(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	m, err := r.Store().Get(c.ctx, review.Members, c.path("id"))
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, status(http.StatusNotFound, "not found: '%s'", c.path("id"))
	}
	tok, err := r.RotateToken(c.ctx, c.path("id"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": c.path("id"), "name": m["name"], "token": tok}, nil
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
func (g *API) discussions(c *call, r *review.Review, state, who, actor string) (*discussionPage, error) {
	rows, err := r.Store().Rows(c.ctx, review.Comments, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	d, err := g.newDescriber(c, r)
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

// discussionsRoute answers GET /ui/team/discussions.
func (g *API) discussionsRoute(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return g.discussions(c, r, c.q("state", "open"), c.q("who_", ""), c.actor())
}

// inbox answers GET /ui/team/inbox: notifications, assigned work, owned classes with what is left to check in
// them, the actor's open discussions and the open proposals the actor may decide or wrote.
func (g *API) inbox(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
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
	work, err := g.assignedTo(c, r, actor)
	if err != nil {
		return nil, err
	}
	owned, err := g.ownedWork(c, r, actor)
	if err != nil {
		return nil, err
	}
	talks, err := g.discussions(c, r, "open", "me", actor)
	if err != nil {
		return nil, err
	}
	props, err := g.inboxProposals(c, r, actor)
	if err != nil {
		return nil, err
	}
	return map[string]any{"notifications": shown, "unread": unread, "assigned": work, "owned": owned,
		"discussions": talks.Items, "proposals": props}, nil
}

// assignedTo is the open work assigned to the actor, each with its label and link.
func (g *API) assignedTo(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	open, err := r.OpenAssignments(c.ctx)
	if err != nil {
		return nil, err
	}
	d, err := g.newDescriber(c, r)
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
func (g *API) ownedWork(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	own, err := r.OwnerMap(c.ctx, w.o)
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
			"facts": facts[cid], "review": w.elementReview(cid, w.o.Classes[cid].Origin)})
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

// elementReview is the review tag of a class or property: its tag, else REVIEWED when a person or the seed made it.
func (w *wb) elementReview(id, origin string) string {
	if t, ok := w.c.Tags[id]; ok && t != "" {
		return t
	}
	if origin == "human" || origin == "seed" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// inboxProposals are the open proposals a steward may decide, or the actor wrote.
func (g *API) inboxProposals(c *call, r *review.Review, actor string) ([]map[string]any, error) {
	me, err := meOf(c, r, actor)
	if err != nil {
		return nil, err
	}
	steward := me.Can.Steward
	all, err := proposalList(c, r, "open")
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

// teamQueue answers GET /ui/team/queue.
func (g *API) teamQueue(c *call) (any, error) {
	offset, err := c.qint("offset", 0)
	if err != nil {
		return nil, err
	}
	limit, err := c.qint("limit", 25)
	if err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	res, err := r.WorkQueue(c.ctx, review.QueueQuery{Actor: c.actor(), Scope: c.q("scope", "all"),
		Kind: c.q("kind", ""), Offset: offset, Limit: min(limit, 200), Order: c.q("order", "active")})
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
	Assignee loose.Text         `json:"assignee"`
	Owner    loose.Text         `json:"owner"`
	Parts    map[string]float64 `json:"parts"`
	Spot     *bool              `json:"spot,omitempty"`
	Learn    map[string]float64 `json:"learn,omitempty"`
	review.QueueDetail
}

// workItemOf is a queue item as the work queue returns it.
func workItemOf(it *review.QueueItem) workItem {
	out := workItem{Kind: it.Kind, ID: it.ID, Score: it.Score, Reasons: list(it.Reasons),
		Assignee: loose.Text(it.Assignee), Owner: loose.Text(it.Owner), Parts: it.Parts, Learn: it.Learn,
		QueueDetail: it.Detail}
	if it.Learn != nil {
		out.Spot = &it.Spot
	}
	return out
}

// quality answers GET /ui/team/quality.
func (g *API) quality(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	return r.Quality(c.ctx)
}

// views answers GET /ui/team/views.
func (g *API) views(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Views(c.ctx, c.actor())
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		out = append(out, withScope(c.ctx, v))
	}
	return out, nil
}

// saveView answers POST /ui/team/views.
func (g *API) saveView(c *call) (any, error) {
	var body struct {
		Name   string         `json:"name"`
		View   string         `json:"view"`
		Query  map[string]any `json:"query"`
		Shared bool           `json:"shared"`
	}
	if err := c.decode(&body); err != nil {
		return nil, err
	}
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	id, err := r.SaveView(c.ctx, body.Name, body.View, body.Query, body.Shared, c.actor())
	if err != nil {
		return nil, err
	}
	return &Raw{Status: http.StatusCreated, JSON: map[string]any{"id": id}}, nil
}

// deleteView answers DELETE /ui/team/views/{id}.
func (g *API) deleteView(c *call) (any, error) {
	r, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return nil, err
	}
	me, err := meOf(c, r, c.actor())
	if err != nil {
		return nil, err
	}
	steward := me.Can.Steward
	if err := r.DeleteView(c.ctx, c.path("id"), c.actor(), steward); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": c.path("id")}, nil
}

// glossary answers GET /ui/team/glossary.
func (g *API) glossary(c *call) (any, error) {
	return g.glossaryTerms(c)
}

// glossaryTerms lists every active class and property as a term, by label.
func (g *API) glossaryTerms(c *call) ([]*term, error) {
	w, err := g.load(c.ctx)
	if err != nil {
		return nil, err
	}
	own, err := w.r.OwnerMap(c.ctx, w.o)
	if err != nil {
		return nil, err
	}
	inst, facts, err := w.uses()
	if err != nil {
		return nil, err
	}
	marks, err := g.marksOf(c)
	if err != nil {
		return nil, err
	}
	out := []*term{}
	add := func(t *term, origin string) {
		t.Owner, t.Review = loose.Text(own[t.ID]), w.elementReview(t.ID, origin)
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
		add(&term{ID: cl.ID, Kind: "class", Label: cl.Label, Definition: cl.Definition, Aliases: list(cl.Aliases),
			Examples: list(cl.Examples), Locked: cl.Locked, Uses: inst[cl.ID], Context: ctxt}, cl.Origin)
	}
	for _, p := range w.o.ActiveProperties("") {
		card := "many values"
		if p.Cardinality == "one" {
			card = "one value"
		}
		ctxt := w.classLabel(p.Domain) + " to " + w.classLabel(p.Range) + ", " + card
		add(&term{ID: p.ID, Kind: "property", Label: p.Label, Definition: p.Definition, Aliases: list(p.Aliases),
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
	Owner      loose.Text `json:"owner"`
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

// activity answers GET /ui/team/activity: one feed of corrections from the op log and the talk around them.
func (g *API) activity(c *call) (any, error) {
	limit, err := c.qint("limit", 80)
	if err != nil {
		return nil, err
	}
	who, kind := c.q("member", ""), c.q("kind", "")
	w, err := g.load(c.ctx)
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
		if e := loose.String(first["entity"]); e != "" {
			link = "#/entities/" + e
		} else if gr["layer"] == "tbox" && loose.String(gr["version"]) != "" {
			link = "#/history/" + loose.String(gr["version"])
		}
		text := []rune(loose.String(first["text"]))
		t := ""
		if len(text) > 0 {
			t = strings.ToLower(string(text[:1])) + string(text[1:])
		}
		if n, _ := gr["count"].(int); n > 1 {
			t += " and " + loose.Show(n-1) + " more"
		}
		out = append(out, feedItem{Kind: feedEdit, Actor: loose.String(gr["author"]), Text: t, Link: link,
			At: loose.String(gr["at"])})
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
func (g *API) weekCounts(c *call, r *review.Review) (map[string]int, map[string]int, error) {
	since := sevenDays()
	acts, err := g.actions(c, r, since)
	if err != nil {
		return nil, nil, err
	}
	done := map[string]int{}
	for _, a := range acts {
		done[a[0]]++
	}
	cs, err := r.Store().Rows(c.ctx, review.Comments, store.Query{Where: expr.Gt("created_at", since)})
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
func (g *API) actions(c *call, r *review.Review, since string) ([][2]string, error) {
	reg, err := g.d.RegistryIn(c.ctx)
	if err != nil {
		return nil, err
	}
	k, err := g.d.KnowledgeIn(c.ctx)
	if err != nil {
		return nil, err
	}
	where := expr.And(expr.Eq("author_kind", "human"), expr.Ge("created_at", since))
	t, err := reg.St.Rows(c.ctx, registry.OpLog, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	a, err := k.Store().Rows(c.ctx, knowledge.Oplog, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, row := range append(t, a...) {
		out = append(out, [2]string{store.Str(row, "author"), firstN(store.Str(row, "created_at"), 10)})
	}
	tags, err := r.Store().Rows(c.ctx, review.ReviewTags, store.Query{Where: expr.Ge("at", since)})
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
