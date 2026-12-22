// The team (team.py): people and roles, discussion threads with mentions, notifications, ownership and
// assignment. None of it is a gate; every correction still goes through tags and decisions, so locks, rules and
// the audit log behave as they do for any other caller.

package review

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// Roles are the team roles, least first.
var Roles = []string{"viewer", "curator", "steward", "admin"}

// RoleHelp says what each role may do.
var RoleHelp = map[string]string{
	"viewer":  "Reads everything, comments, proposes schema changes, saves views",
	"curator": "Also reviews and corrects entities and facts, merges duplicates, takes and hands out work",
	"steward": "Also edits the ontology directly, decides proposals and agent schema changes, undoes versions, " +
		"runs the agents",
	"admin": "Also manages people, roles and access tokens",
}

// membersLock names the lock that changes to the team take turns under, so that names stay unique and an admin is left.
const membersLock = "members"

// Kinds are the kinds of target a comment or assignment may be about.
var Kinds = []string{"fact", "entity", "class", "property", "proposal", "document"}

// mention finds @[Full Name] and @name mentions.
var mention = regexp.MustCompile(`@\[([^\]]+)\]|@([\p{L}\p{N}_][\p{L}\p{N}_.\-]*)`)

// shortMention turns @[Full Name] into @Full Name.
var shortMention = regexp.MustCompile(`@\[([^\]]+)\]`)

// Rank is the rank of a role, -1 when it is not one.
func Rank(role string) int {
	return slices.Index(Roles, role)
}

// hashToken is the stored form of an access token.
func hashToken(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

// newToken makes a personal access token (as secrets.token_urlsafe(24)).
func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "ont_" + base64.RawURLEncoding.EncodeToString(b)
}

// Member finds an active member by name, case aside; nil when there is none.
func (r *Review) Member(ctx context.Context, name string) (store.Row, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return nil, nil
	}
	rows, err := r.rows(ctx, Members, expr.Eq("active", true))
	if err != nil {
		return nil, err
	}
	for _, m := range rows {
		if strings.ToLower(store.Str(m, "name")) == name {
			return m, nil
		}
	}
	return nil, nil
}

// teamName is a member's name as the team writes it. The name of someone who is not on the team stays as it is given.
func (r *Review) teamName(ctx context.Context, name string) (string, error) {
	m, err := r.Member(ctx, name)
	if err != nil || m == nil {
		return name, err
	}
	return store.Str(m, "name"), nil
}

// onTeam is a member's name as the team writes it, and an error for someone who is not on the team.
func (r *Review) onTeam(ctx context.Context, name string) (string, error) {
	m, err := r.Member(ctx, name)
	if err != nil || m == nil {
		return "", firstErr(err, invalid("“%s” is not on the team", name))
	}
	return store.Str(m, "name"), nil
}

// MemberByToken finds the active member a token belongs to; nil when there is none.
func (r *Review) MemberByToken(ctx context.Context, token string) (store.Row, error) {
	if token == "" {
		return nil, nil
	}
	rows, err := r.rows(ctx, Members, expr.And(expr.Eq("token_hash", hashToken(token)), expr.Eq("active", true)))
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// Members lists every member by name.
func (r *Review) Members(ctx context.Context) ([]store.Row, error) {
	rows, err := r.rows(ctx, Members, nil)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool { return store.Str(rows[i], "name") < store.Str(rows[j], "name") })
	return rows, nil
}

// names lists the active members' names, sorted.
func (r *Review) names(ctx context.Context) ([]string, error) {
	rows, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range rows {
		if store.Bool(m, "active") {
			out = append(out, store.Str(m, "name"))
		}
	}
	return out, nil
}

// AddMember adds a person to the team and returns the row with the token, the one time it is shown. Whoever
// sets the team up administers it.
func (r *Review) AddMember(ctx context.Context, name, role, email, actor string) (store.Row, error) {
	name = strings.TrimSpace(name)
	if role == "" {
		role = "curator"
	}
	if name == "" || Rank(role) < 0 {
		return nil, invalid("a name and one of these roles are required: %s", strings.Join(Roles, ", "))
	}
	token := newToken()
	ctx = r.acting(ctx, actor, "add member")
	var id string
	err := r.st.Exclusive(ctx, membersLock, func(ctx context.Context) error {
		all, err := r.rows(ctx, Members, nil)
		if err != nil {
			return err
		}
		for _, m := range all {
			if strings.EqualFold(store.Str(m, "name"), name) {
				return invalid("“%s” is already on the team", name)
			}
		}
		if len(all) == 0 {
			role = "admin"
		}
		id, err = r.st.Insert(ctx, Members, store.Row{"name": name, "email": strings.TrimSpace(email), "role": role,
			"token_hash": hashToken(token), "active": true})
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := r.event(ctx, "member", actor, "added "+name+" to the team as "+role, "#/team", id); err != nil {
		return nil, err
	}
	return store.Row{"id": id, "name": name, "role": role, "token": token, "email": strings.TrimSpace(email),
		"active": true}, nil
}

// MemberPatch is what a change to a member sets; nil fields stay.
type MemberPatch struct {
	Role   *string
	Active *bool
	Email  *string
}

// PatchMember changes a member's role, activity or e-mail. The team keeps at least one admin.
func (r *Review) PatchMember(ctx context.Context, id string, p MemberPatch, actor string) (store.Row, error) {
	ctx = r.acting(ctx, actor, "patch member")
	var m, vals store.Row
	err := r.st.Exclusive(ctx, membersLock, func(ctx context.Context) error {
		var err error
		if m, err = r.st.Get(ctx, Members, id); err != nil {
			return err
		}
		if m == nil {
			return notFound(id)
		}
		if vals, err = r.memberVals(ctx, m, p); err != nil {
			return err
		}
		_, err = r.update(ctx, Members, expr.Eq("id", id), vals)
		return err
	})
	if err != nil {
		return nil, err
	}
	if p.Role != nil && *p.Role != store.Str(m, "role") {
		if err := r.event(ctx, "member", actor, "made "+store.Str(m, "name")+" a "+*p.Role, "#/team", id); err != nil {
			return nil, err
		}
		if err := r.notify(ctx, store.Str(m, "name"), "role", actor+" changed your role to "+*p.Role, "#/team",
			actor); err != nil {
			return nil, err
		}
	}
	vals["id"] = id
	return vals, nil
}

// memberVals are the columns a patch changes; it refuses an unknown role and the loss of the last admin.
func (r *Review) memberVals(ctx context.Context, m store.Row, p MemberPatch) (store.Row, error) {
	vals := store.Row{}
	role := store.Str(m, "role")
	if p.Role != nil {
		if Rank(*p.Role) < 0 {
			return nil, invalid("unknown role '%s'", *p.Role)
		}
		vals["role"], role = *p.Role, *p.Role
	}
	if p.Active != nil {
		vals["active"] = *p.Active
	}
	if p.Email != nil {
		vals["email"] = *p.Email
	}
	losing := (role != "admin" || (p.Active != nil && !*p.Active)) && store.Str(m, "role") == "admin" &&
		store.Bool(m, "active")
	if !losing {
		return vals, nil
	}
	n, err := r.st.Count(ctx, Members, expr.And(expr.Eq("role", "admin"), expr.Eq("active", true)))
	if err != nil {
		return nil, err
	}
	if n <= 1 {
		return nil, invalid("the team needs at least one admin")
	}
	return vals, nil
}

// RotateToken gives a member a new access token and returns it.
func (r *Review) RotateToken(ctx context.Context, id string) (string, error) {
	m, err := r.st.Get(ctx, Members, id)
	if err != nil {
		return "", err
	}
	if m == nil {
		return "", notFound(id)
	}
	token := newToken()
	_, err = r.update(ctx, Members, expr.Eq("id", id), store.Row{"token_hash": hashToken(token)})
	return token, err
}

// event appends to the activity feed.
func (r *Review) event(ctx context.Context, kind, actor, text, link, target string) error {
	_, err := r.st.Insert(ctx, Events, store.Row{"kind": kind, "actor": actor, "text": text, "link": link,
		"target_id": target})
	return err
}

// notify tells a member something, unless the member did it or is not on the team.
func (r *Review) notify(ctx context.Context, member, kind, text, link, actor string) error {
	if member == "" || strings.EqualFold(member, actor) {
		return nil
	}
	m, err := r.Member(ctx, member)
	if err != nil || m == nil {
		return err
	}
	_, err = r.st.Insert(ctx, Notifications, store.Row{"member": store.Str(m, "name"), "kind": kind, "text": text,
		"link": link, "actor": actor, "read": false})
	return err
}

// Notifications lists a member's notifications, newest first.
func (r *Review) Notifications(ctx context.Context, member string) ([]store.Row, error) {
	member, err := r.teamName(ctx, member)
	if err != nil {
		return nil, err
	}
	rows, err := r.rows(ctx, Notifications, expr.Eq("member", member))
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	return rows, nil
}

// OwnerMap gives every class and property its owner: a class without one of its own takes its nearest
// ancestor's, a property its domain's.
func (r *Review) OwnerMap(ctx context.Context, o *registry.Ontology) (map[string]string, error) {
	rows, err := r.st.Rows(ctx, Owners, store.Query{})
	if err != nil {
		return nil, err
	}
	direct := map[string]string{}
	for _, row := range rows {
		direct[store.Str(row, "target_id")] = store.Str(row, "owner")
	}
	out := map[string]string{}
	for _, c := range o.ClassList() {
		for _, cid := range append([]string{c.ID}, o.Ancestors(c.ID)...) {
			if w, ok := direct[cid]; ok {
				out[c.ID] = w
				break
			}
		}
	}
	for _, p := range o.PropertyList() {
		if w := direct[p.ID]; w != "" {
			out[p.ID] = w
		} else if w := out[p.Domain]; w != "" {
			out[p.ID] = w
		}
	}
	return out, nil
}

// SetOwner makes a member the owner of a class or property, or clears its owner.
func (r *Review) SetOwner(ctx context.Context, target, owner, actor string) error {
	if err := r.needSchema(); err != nil {
		return err
	}
	o, err := r.schema.Ontology(ctx)
	if err != nil {
		return err
	}
	_, label, ok := elementOf(o, target)
	if !ok {
		return notFound(target)
	}
	if owner != "" {
		if owner, err = r.onTeam(ctx, owner); err != nil {
			return err
		}
	}
	ctx = r.acting(ctx, actor, "set owner")
	if _, err := r.st.Delete(ctx, Owners, expr.Eq("target_id", target)); err != nil {
		return err
	}
	if owner != "" {
		if _, err := r.st.Insert(ctx, Owners, store.Row{"target_id": target, "owner": owner, "set_by": actor,
			"at": store.Now()}); err != nil {
			return err
		}
	}
	link := "#/ontology/" + target
	text := "removed the owner of “" + label + "”"
	if owner != "" {
		text = "made " + owner + " the owner of “" + label + "”"
	}
	if err := r.event(ctx, "owner", actor, text, link, target); err != nil {
		return err
	}
	return r.notify(ctx, owner, "owner", actor+" made you the owner of “"+label+"”", link, actor)
}

// firstErr returns the first non-nil error.
func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// OpenAssignments lists the open assignments, newest first. One closes itself once its fact or entity has been
// reviewed or its fact is gone. A look at the past leaves those out and writes nothing.
func (r *Review) OpenAssignments(ctx context.Context) ([]store.Row, error) {
	rows, err := r.rows(ctx, Assignments, expr.Eq("status", "open"))
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	slices.Reverse(rows)
	tags, err := r.Tags(ctx)
	if err != nil {
		return nil, err
	}
	gone, err := r.goneFacts(ctx, rows)
	if err != nil {
		return nil, err
	}
	past := store.ViewOf(ctx) != nil
	var keep []store.Row
	for _, a := range rows {
		k, id := store.Str(a, "target_kind"), store.Str(a, "target_id")
		reviewed := tags[id] != "" && tags[id] != "UNREVIEWED"
		if (k == "fact" || k == "entity") && (reviewed || gone[id]) {
			if past {
				continue
			}
			if _, err := r.update(ctx, Assignments, expr.Eq("id", store.Str(a, "id")), store.Row{"status": "done",
				"done_at": store.Now()}); err != nil {
				return nil, err
			}
			continue
		}
		keep = append(keep, a)
	}
	return keep, nil
}

// goneFacts are the facts assigned that are no longer live.
func (r *Review) goneFacts(ctx context.Context, rows []store.Row) (map[string]bool, error) {
	out := map[string]bool{}
	if r.graph == nil {
		return out, nil
	}
	for _, a := range rows {
		if store.Str(a, "target_kind") != "fact" {
			continue
		}
		f, err := r.graph.Fact(ctx, store.Str(a, "target_id"))
		if err != nil {
			return nil, err
		}
		if f != nil && !live(f) {
			out[store.Str(f, "id")] = true
		}
	}
	return out, nil
}

// Assign hands targets to a member (or takes them back with no assignee) and returns how many it moved.
func (r *Review) Assign(ctx context.Context, targets []TagTarget, assignee, note, actor string) (int, error) {
	if assignee != "" {
		var err error
		if assignee, err = r.onTeam(ctx, assignee); err != nil {
			return 0, err
		}
	}
	ctx = r.acting(ctx, actor, "assign")
	done := 0
	var first TagTarget
	for _, t := range targets {
		if !slices.Contains(Kinds, t.Kind) || t.ID == "" {
			continue
		}
		if _, err := r.update(ctx, Assignments, expr.And(expr.Eq("target_id", t.ID), expr.Eq("status", "open")),
			store.Row{"status": "moved", "done_at": store.Now()}); err != nil {
			return 0, err
		}
		if assignee != "" {
			if _, err := r.st.Insert(ctx, Assignments, store.Row{"target_kind": t.Kind, "target_id": t.ID,
				"assignee": assignee, "assigned_by": actor, "note": note, "status": "open"}); err != nil {
				return 0, err
			}
		}
		if done == 0 {
			first = t
		}
		done++
	}
	if done == 0 || assignee == "" {
		return done, nil
	}
	return done, r.toldAssigned(ctx, first, done, assignee, note, actor)
}

// toldAssigned records an assignment in the feed and tells the assignee.
func (r *Review) toldAssigned(ctx context.Context, first TagTarget, done int, assignee, note, actor string) error {
	v, err := r.look(ctx)
	if err != nil {
		return err
	}
	label, link, err := r.describe(ctx, v, first.Kind, first.ID)
	if err != nil {
		return err
	}
	what := "“" + label + "”"
	if done > 1 {
		what, link = itoa(done)+" items", "#/inbox"
	}
	if err := r.event(ctx, "assign", actor, "assigned "+what+" to "+assignee, link, first.ID); err != nil {
		return err
	}
	text := actor + " assigned " + what + " to you"
	if note != "" {
		text += ": " + note
	}
	return r.notify(ctx, assignee, "assign", text, link, actor)
}

// Finish closes the open assignments of a target.
func (r *Review) Finish(ctx context.Context, target string) (int, error) {
	return r.update(ctx, Assignments, expr.And(expr.Eq("target_id", target), expr.Eq("status", "open")),
		store.Row{"status": "done", "done_at": store.Now()})
}

// Thread is one discussion: its root's id, whether it is resolved and by whom, and its comments in order.
type Thread struct {
	ID         string
	Resolved   bool
	ResolvedBy string
	Comments   []store.Row
}

// Threads lists the discussions about a target: open ones first, then by when they started.
func (r *Review) Threads(ctx context.Context, target string) ([]Thread, error) {
	rows, err := r.rows(ctx, Comments, expr.Eq("target_id", target))
	if err != nil {
		return nil, err
	}
	by := map[string]*Thread{}
	var order []string
	for _, c := range rows {
		if id := store.Str(c, "id"); id == store.Str(c, "thread_id") {
			by[id] = &Thread{ID: id, Resolved: store.Bool(c, "resolved"), ResolvedBy: store.Str(c, "resolved_by")}
			order = append(order, id)
		}
	}
	for _, c := range rows {
		if t := by[store.Str(c, "thread_id")]; t != nil {
			t.Comments = append(t.Comments, c)
		}
	}
	out := make([]Thread, 0, len(order))
	for _, id := range order {
		out = append(out, *by[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Resolved != out[j].Resolved {
			return !out[i].Resolved
		}
		return store.Str(out[i].Comments[0], "created_at") < store.Str(out[j].Comments[0], "created_at")
	})
	return out, nil
}

// Comment adds a comment, a new thread or a reply, tells the people mentioned and those who follow the target,
// and reopens a resolved thread it replies to.
func (r *Review) Comment(ctx context.Context, kind, target, body, thread, actor string) (store.Row, error) {
	text := strings.TrimSpace(body)
	if text == "" || !slices.Contains(Kinds, kind) {
		return nil, invalid("write something first")
	}
	root, err := r.rootOf(ctx, thread, target)
	if err != nil {
		return nil, err
	}
	mentioned, err := r.mentions(ctx, text)
	if err != nil {
		return nil, err
	}
	if actor, err = r.teamName(ctx, actor); err != nil {
		return nil, err
	}
	cid := textutil.NewID("com")
	tid := cid
	if root != nil {
		tid = store.Str(root, "id")
	}
	ctx = r.acting(ctx, actor, "comment")
	row := store.Row{"id": cid, "target_kind": kind, "target_id": target, "thread_id": tid, "body": text,
		"author": actor, "mentions": anyStrings(mentioned), "resolved": false}
	if _, err := r.st.Insert(ctx, Comments, row); err != nil {
		return nil, err
	}
	if root != nil && store.Bool(root, "resolved") {
		if _, err := r.update(ctx, Comments, expr.Eq("id", store.Str(root, "id")), store.Row{"resolved": false,
			"resolved_by": nil}); err != nil {
			return nil, err
		}
	}
	if err := r.tellComment(ctx, kind, target, text, root, mentioned, actor); err != nil {
		return nil, err
	}
	return r.st.Get(ctx, Comments, cid)
}

// rootOf is the first comment of the thread that a reply joins, nil for a new thread. The thread may be named by any
// of its comments.
func (r *Review) rootOf(ctx context.Context, thread, target string) (store.Row, error) {
	if thread == "" {
		return nil, nil
	}
	root, err := r.st.Get(ctx, Comments, thread)
	if err != nil {
		return nil, err
	}
	if tid := store.Str(root, "thread_id"); root != nil && tid != thread {
		if root, err = r.st.Get(ctx, Comments, tid); err != nil {
			return nil, err
		}
	}
	if root == nil || store.Str(root, "target_id") != target {
		return nil, notFound(thread)
	}
	return root, nil
}

// mentions are the team members a text mentions, in the order first mentioned.
func (r *Review) mentions(ctx context.Context, text string) ([]string, error) {
	names, err := r.names(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]string{}
	for _, n := range names {
		known[strings.ToLower(n)] = n
	}
	var out []string
	for _, m := range mention.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if n, ok := known[strings.ToLower(name)]; ok && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// anyStrings turns strings into a JSON list.
func anyStrings(xs []string) []any {
	out := make([]any, 0, len(xs))
	for _, x := range xs {
		out = append(out, x)
	}
	return out
}

// tellComment records a comment in the feed and notifies the mentioned and the target's followers.
func (r *Review) tellComment(ctx context.Context, kind, target, text string, root store.Row, mentioned []string,
	actor string) error {
	v, err := r.look(ctx)
	if err != nil {
		return err
	}
	label, link, err := r.describe(ctx, v, kind, target)
	if err != nil {
		return err
	}
	short := shortMention.ReplaceAllString(text, "@$1")
	if utf8.RuneCountInString(short) > 140 {
		short = string([]rune(short)[:137]) + "…"
	}
	verb := "commented"
	if root != nil {
		verb = "replied"
	}
	if err := r.event(ctx, "comment", actor, verb+" on “"+label+"”: "+short, link, target); err != nil {
		return err
	}
	for _, m := range mentioned {
		if err := r.notify(ctx, m, "mention", actor+" mentioned you on “"+label+"”: "+short, link, actor); err != nil {
			return err
		}
	}
	audience, err := r.audience(ctx, v, kind, target, root)
	if err != nil {
		return err
	}
	nkind := "comment"
	if root != nil {
		nkind = "reply"
	}
	for _, m := range audience {
		if !slices.Contains(mentioned, m) {
			if err := r.notify(ctx, m, nkind, actor+" "+verb+" on “"+label+"”: "+short, link, actor); err != nil {
				return err
			}
		}
	}
	return nil
}

// audience are the people who follow a target: the thread's authors, the assignees, the owner of its class or
// property and a proposal's author.
func (r *Review) audience(ctx context.Context, v *view, kind, target string, root store.Row) ([]string, error) {
	set := map[string]bool{}
	if root != nil {
		rows, err := r.rows(ctx, Comments, expr.Eq("thread_id", store.Str(root, "id")))
		if err != nil {
			return nil, err
		}
		for _, c := range rows {
			set[store.Str(c, "author")] = true
		}
	}
	as, err := r.rows(ctx, Assignments, expr.And(expr.Eq("target_id", target), expr.Eq("status", "open")))
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		set[store.Str(a, "assignee")] = true
	}
	cls, err := r.classOf(ctx, v, kind, target, set)
	if err != nil {
		return nil, err
	}
	own, err := r.OwnerMap(ctx, v.o)
	if err != nil {
		return nil, err
	}
	if w := own[cls]; w != "" {
		set[w] = true
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

// classOf is the class or property whose owner follows a target; a proposal's author joins the audience.
func (r *Review) classOf(ctx context.Context, v *view, kind, target string, set map[string]bool) (string, error) {
	switch kind {
	case "entity":
		if e := v.resolve(target); e != nil {
			return store.Str(e, "class_id"), nil
		}
		return "", nil
	case "fact":
		if r.graph == nil {
			return "", nil
		}
		a, err := r.graph.Fact(ctx, target)
		if err != nil || a == nil {
			return "", err
		}
		return store.Str(a, "property_id"), nil
	case "proposal":
		p, err := r.st.Get(ctx, Proposals, target)
		if err != nil {
			return "", err
		}
		if p != nil {
			set[store.Str(p, "author")] = true
		}
	}
	return target, nil
}

// Resolve resolves or reopens a thread.
func (r *Review) Resolve(ctx context.Context, thread string, resolved bool, actor string) (store.Row, error) {
	root, err := r.st.Get(ctx, Comments, thread)
	if err != nil {
		return nil, err
	}
	if root == nil || store.Str(root, "id") != store.Str(root, "thread_id") {
		return nil, notFound(thread)
	}
	ctx = r.acting(ctx, actor, "resolve")
	var by any
	if resolved {
		by = actor
	}
	if _, err := r.update(ctx, Comments, expr.Eq("id", thread), store.Row{"resolved": resolved,
		"resolved_by": by}); err != nil {
		return nil, err
	}
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	label, link, err := r.describe(ctx, v, store.Str(root, "target_kind"), store.Str(root, "target_id"))
	if err != nil {
		return nil, err
	}
	verb := "reopened"
	if resolved {
		verb = "resolved"
	}
	if err := r.event(ctx, "resolve", actor, verb+" a discussion on “"+label+"”", link,
		store.Str(root, "target_id")); err != nil {
		return nil, err
	}
	if resolved {
		if err := r.notify(ctx, store.Str(root, "author"), "resolve", actor+" resolved your discussion on “"+label+
			"”", link, actor); err != nil {
			return nil, err
		}
	}
	return r.st.Get(ctx, Comments, thread)
}
