// A person's alerts: the list with its counts, the bell's count, read, done, snooze, keeping an ended fact, and
// the person's preferences. An alert's read state is its notification's, so the inbox and the alerts screen agree.

package alerts

import (
	"context"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
)

// Counts are a person's open alerts by kind, unread, done and snoozed.
type Counts struct {
	Open    map[string]int
	Unread  int
	Done    int
	Snoozed int
}

// Listing is one page of a person's alerts.
type Listing struct {
	Items   []store.Row
	Total   int
	Counts  Counts
	Watches int
	Member  bool
}

// ListQuery selects alerts: by kind, state (open, done, snoozed or all, open by default) and entity.
type ListQuery struct {
	Kind     string
	State    string
	EntityID string
	Limit    int
	Offset   int
}

// readMap is the read state of the alerts' notifications.
func (a *Alerts) readMap(ctx context.Context, rows []store.Row) (map[string]bool, error) {
	var ids []string
	for _, r := range rows {
		if n := store.Str(r, "notification_id"); n != "" {
			ids = append(ids, n)
		}
	}
	if len(ids) == 0 {
		return map[string]bool{}, nil
	}
	return a.team.ReadState(ctx, ids)
}

// mine reads a person's alerts, newest first, with read and snoozed filled in.
func (a *Alerts) mine(ctx context.Context, actor string, where expr.Expr) ([]store.Row, error) {
	rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.And(expr.Eq("member", actor), where),
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}})
	if err != nil {
		return nil, err
	}
	read, err := a.readMap(ctx, rows)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	for _, r := range rows {
		rd, ok := read[store.Str(r, "notification_id")]
		r["read"] = rd || !ok
		su := store.Str(r, "snoozed_until")
		r["snoozed"] = su != "" && su > now
	}
	return rows, nil
}

// keep tells whether an alert is in a state.
func keep(r store.Row, state string) bool {
	switch state {
	case "done":
		return store.Str(r, "state") == "done"
	case "snoozed":
		return store.Bool(r, "snoozed")
	case "all":
		return true
	}
	return store.Str(r, "state") == "open" && !store.Bool(r, "snoozed")
}

// countsOf counts alerts: open by kind (and unread), done and snoozed.
func countsOf(rows []store.Row) Counts {
	c := Counts{Open: map[string]int{"all": 0}}
	for _, k := range Kinds {
		c.Open[k] = 0
	}
	for _, r := range rows {
		switch {
		case store.Str(r, "state") == "done":
			c.Done++
		case store.Bool(r, "snoozed"):
			c.Snoozed++
		default:
			c.Open[store.Str(r, "kind")]++
			c.Open["all"]++
			if !store.Bool(r, "read") {
				c.Unread++
			}
		}
	}
	return c
}

// List returns a person's alerts, newest first, with counts per kind.
func (a *Alerts) List(ctx context.Context, actor string, q ListQuery) (Listing, error) {
	rows, err := a.mine(ctx, actor, nil)
	if err != nil {
		return Listing{}, err
	}
	c := countsOf(rows)
	var items []store.Row
	for _, r := range rows {
		if keep(r, q.State) && (q.Kind == "" || store.Str(r, "kind") == q.Kind) &&
			(q.EntityID == "" || store.Str(r, "entity_id") == q.EntityID) {
			items = append(items, r)
		}
	}
	out := Listing{Total: len(items), Counts: c}
	if q.Limit <= 0 {
		q.Limit = 200
	}
	lo := min(q.Offset, len(items))
	out.Items = items[lo:min(len(items), lo+q.Limit)]
	if out.Watches, err = a.st.Count(ctx, Watches, expr.Eq("member", actor)); err != nil {
		return Listing{}, err
	}
	m, err := memberOf(ctx, a.team, actor)
	out.Member = m != nil
	return out, err
}

// Count returns a person's open and unread alerts (snoozed ones left out) and the five newest unread.
func (a *Alerts) Count(ctx context.Context, actor string) (int, int, []store.Row, error) {
	rows, err := a.mine(ctx, actor, expr.Eq("state", "open"))
	if err != nil {
		return 0, 0, nil, err
	}
	open, unread := 0, []store.Row{}
	for _, r := range rows {
		if store.Bool(r, "snoozed") {
			continue
		}
		open++
		if !store.Bool(r, "read") {
			unread = append(unread, r)
		}
	}
	return open, len(unread), unread[:min(5, len(unread))], nil
}

// one reads one of the caller's alerts.
func (a *Alerts) one(ctx context.Context, actor, aid string) (store.Row, error) {
	r, err := a.st.Get(ctx, alertRows, aid)
	if err != nil {
		return nil, err
	}
	if r == nil || store.Str(r, "member") != actor {
		return nil, notFound(aid)
	}
	return r, nil
}

// Get returns one of the caller's alerts with its read and snoozed state.
func (a *Alerts) Get(ctx context.Context, actor, aid string) (store.Row, error) {
	if _, err := a.one(ctx, actor, aid); err != nil {
		return nil, err
	}
	rows, err := a.mine(ctx, actor, expr.Eq("id", aid))
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// MarkRead marks the caller's alerts read (all of them when ids is empty) and returns how many were unread.
func (a *Alerts) MarkRead(ctx context.Context, actor string, ids []string) (int, error) {
	var where expr.Expr
	if len(ids) > 0 {
		where = expr.In("id", ids...)
	}
	rows, err := a.st.Rows(ctx, alertRows, store.Query{Where: expr.And(expr.Eq("member", actor), where),
		Cols: []string{"notification_id"}})
	if err != nil {
		return 0, err
	}
	var nids []string
	for _, r := range rows {
		if n := store.Str(r, "notification_id"); n != "" {
			nids = append(nids, n)
		}
	}
	if len(nids) == 0 {
		return 0, nil
	}
	return a.team.MarkRead(ctx, nids)
}

// SetState opens or closes one of the caller's alerts, done also reads it.
func (a *Alerts) SetState(ctx context.Context, actor, aid, state string) error {
	if state != "open" && state != "done" {
		return invalid("state is open or done")
	}
	if _, err := a.one(ctx, actor, aid); err != nil {
		return err
	}
	vals := store.Row{"state": state, "done_at": nil, "snoozed_until": nil}
	if state == "done" {
		vals["done_at"] = store.Now()
	}
	if _, err := a.st.Update(ctx, alertRows, expr.Eq("id", aid), "", vals); err != nil {
		return err
	}
	if state == "done" {
		_, err := a.MarkRead(ctx, actor, []string{aid})
		return err
	}
	return nil
}

// DoneAll closes the caller's open alerts (those of ids, or all) and reads them.
func (a *Alerts) DoneAll(ctx context.Context, actor string, ids []string) (int, error) {
	if _, err := a.MarkRead(ctx, actor, ids); err != nil {
		return 0, err
	}
	w := []expr.Expr{expr.Eq("member", actor), expr.Eq("state", "open")}
	if len(ids) > 0 {
		w = append(w, expr.In("id", ids...))
	}
	return a.st.Update(ctx, alertRows, expr.And(w...), "", store.Row{"state": "done", "done_at": store.Now()})
}

// Snooze hides one of the caller's alerts for days (0 wakes it up, at most 90) and returns until when.
func (a *Alerts) Snooze(ctx context.Context, actor, aid string, days int) (string, error) {
	if days < 0 || days > 90 {
		return "", invalid("days is 0 to 90")
	}
	if _, err := a.one(ctx, actor, aid); err != nil {
		return "", err
	}
	var until any
	if days > 0 {
		until = time.Now().UTC().Add(time.Duration(days)*24*time.Hour).Format("2006-01-02T15:04:05.000") + "+00:00"
	}
	if _, err := a.st.Update(ctx, alertRows, expr.Eq("id", aid), "", store.Row{"snoozed_until": until,
		"state": "open"}); err != nil {
		return "", err
	}
	if days > 0 {
		_, err := a.MarkRead(ctx, actor, []string{aid})
		return until.(string), err
	}
	return "", nil
}

// moveNeeds is the refusal of a scan from another moment.
const moveNeeds = "Looking for changes as of another moment needs the curator role."

// MayMove refuses a scan from another moment to a member of the team below curator.
func (a *Alerts) MayMove(ctx context.Context, actor string) error {
	m, err := memberOf(ctx, a.team, actor)
	if err == nil && m != nil && rank(m.Role) < rank("curator") {
		err = forbidden(moveNeeds)
	}
	return err
}

// extendable returns the fact of an alert the caller may keep: their own expiry alert, as a curator, about a fact
// still on record as it was.
func (a *Alerts) extendable(ctx context.Context, actor, aid string) (store.Row, error) {
	al, err := a.one(ctx, actor, aid)
	if err != nil {
		return nil, err
	}
	m, err := memberOf(ctx, a.team, actor)
	if err != nil {
		return nil, err
	}
	if m == nil || rank(m.Role) < rank("curator") {
		return nil, forbidden("Changing when a fact holds needs the curator role.")
	}
	ev, fid := store.Str(al, "event"), store.Str(al, "fact_id")
	if (ev != "expired" && ev != "expiring" && ev != "ended") || fid == "" {
		return nil, invalid("only a fact that ended or is about to end can be extended")
	}
	f, err := a.fact(ctx, fid)
	if err != nil {
		return nil, err
	}
	if st := store.Str(f, "status"); f == nil || (st != "committed" && st != "superseded") {
		return nil, invalid("this fact is no longer on record as it was")
	}
	return f, nil
}

// Extend answers an expiry alert when the fact still holds: its end moves to a later day (validTo), or goes. It
// needs the curator role, and closes the alert.
func (a *Alerts) Extend(ctx context.Context, actor, aid, validTo string) (string, string, error) {
	f, err := a.extendable(ctx, actor, aid)
	if err != nil {
		return "", "", err
	}
	fid := store.Str(f, "id")
	vt, err := bitemporal.NormTime(validTo)
	if err != nil {
		return "", "", invalid("%v", err)
	}
	if vf := store.Str(f, "valid_from"); vt != "" && (vt <= bitemporal.Today() || (vf != "" && vt <= vf)) {
		return "", "", invalid("the new end must be a day in the future")
	}
	why := "still holds: end removed"
	if vt != "" {
		why = "still holds: end moved to " + vt
	}
	if err := a.k.KeepHolding(ctx, fid, vt, actor, why); err != nil {
		return "", "", err
	}
	return fid, vt, a.SetState(ctx, actor, aid, "done")
}

// PrefsIn changes preferences, nil fields stay.
type PrefsIn struct {
	Reviewed *bool
	Assigned *bool
	Owned    *bool
	SoonDays *int
}

// GetPrefs returns a person's preferences, the defaults where they set none.
func (a *Alerts) GetPrefs(ctx context.Context, actor string) (Preferences, error) {
	row, err := a.st.Get(ctx, Prefs, actor)
	if err != nil {
		return Preferences{}, err
	}
	return preferencesOf(row), nil
}

// SetPrefs changes a person's preferences and returns them.
func (a *Alerts) SetPrefs(ctx context.Context, actor string, in PrefsIn) (Preferences, error) {
	if in.SoonDays != nil && (*in.SoonDays < 0 || *in.SoonDays > maxSoon) {
		return Preferences{}, invalid("soon_days is 0 to %d", maxSoon)
	}
	vals := store.Row{"updated_at": store.Now()}
	for k, v := range map[string]*bool{"reviewed": in.Reviewed, "assigned": in.Assigned, "owned": in.Owned} {
		if v != nil {
			vals[k] = *v
		}
	}
	if in.SoonDays != nil {
		vals["soon_days"] = *in.SoonDays
	}
	n, err := a.st.Update(ctx, Prefs, expr.Eq("member", actor), "", vals)
	if err != nil {
		return Preferences{}, err
	}
	if n == 0 {
		vals["member"] = actor
		if _, err := a.st.Insert(ctx, Prefs, vals); err != nil {
			return Preferences{}, err
		}
	}
	return a.GetPrefs(ctx, actor)
}
