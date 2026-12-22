// Events from the knowledge domain's version log: each new version of a fact or an entity since the last scan,
// compared with the version before it.

package alerts

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// newest is the latest transaction time in the knowledge version log, empty when there is none.
func (a *Alerts) newest(ctx context.Context) (string, error) {
	got, err := a.k.Store().Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"})
	if err != nil || len(got) == 0 || got[0] == nil {
		return "", err
	}
	s, _ := got[0].(string)
	return s, nil
}

// logPage is how many versions one read of the log returns.
var logPage = 2000

// progress is how far a scan read the log: the cursor to keep once its events are delivered, nil to leave it, and
// whether it left news for the next scan because a write under way took too long.
type progress struct {
	cursor *string
	behind bool
}

// fromLog reads the versions after the cursor (since, else where the last scan stopped) and turns them into events. A
// replay from since moves no cursor, so it reads what is there. The first scan ever only sets the cursor: what is
// already there is the baseline, not news.
func (a *Alerts) fromLog(ctx context.Context, l *look, since string) ([]*event, progress, error) {
	newest, err := a.newest(ctx)
	if err != nil {
		return nil, progress{}, err
	}
	if since != "" {
		out, err := a.between(ctx, l, since, newest)
		return out, progress{}, err
	}
	v, err := a.st.KVGet(ctx, cursorKey, nil)
	if err != nil {
		return nil, progress{}, err
	}
	log := &a.sh.of(a.st.Scope()).log
	bookmark := func(ctx context.Context) (err error) {
		newest, err = a.newest(ctx)
		return err
	}
	if v == nil {
		err := log.Wait(ctx, a.k.Store(), bookmark)
		return nil, progress{cursor: &newest}, err
	}
	cursor, _ := v.(string)
	if newest <= cursor {
		return nil, progress{}, nil
	}
	if ok, err := log.Settled(ctx, a.k.Store(), bookmark); err != nil || !ok {
		return nil, progress{behind: true}, err
	}
	out, err := a.between(ctx, l, cursor, newest)
	return out, progress{cursor: &newest}, err
}

// between turns the versions that began after one transaction time and not after another into events.
func (a *Alerts) between(ctx context.Context, l *look, after, upto string) ([]*event, error) {
	news, err := a.news(ctx, after, upto)
	if err != nil {
		return nil, err
	}
	return a.versionEvents(ctx, l, news)
}

// news reads the versions of facts and entities that began after one transaction time and not after another, in the
// order of the log. It goes on from the mark of each page, since many versions can share a time.
func (a *Alerts) news(ctx context.Context, after, upto string) ([]store.Row, error) {
	if upto == "" {
		return nil, nil
	}
	from, err := following(after)
	if err != nil {
		return nil, err
	}
	to, err := following(upto)
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, kind := range []string{"assertions", "entities"} {
		var place store.Mark
		for {
			page, err := a.k.Store().LearnedAfter(ctx, place, kind, from, to, logPage)
			if err != nil {
				return nil, err
			}
			out = append(out, page...)
			if len(page) < logPage {
				break
			}
			place = store.MarkOf(page[len(page)-1])
		}
	}
	slices.SortStableFunc(out, func(x, y store.Row) int {
		return cmp.Or(strings.Compare(store.Str(x, "tx_from"), store.Str(y, "tx_from")),
			strings.Compare(store.Str(x, "vid"), store.Str(y, "vid")))
	})
	return out, nil
}

// following is the first transaction time after another, empty for none.
func following(at string) (string, error) {
	if at == "" {
		return "", nil
	}
	c, err := bitemporal.Canon(at)
	if err != nil {
		return "", invalid("%v", err)
	}
	t, err := time.Parse(time.RFC3339Nano, c)
	if err != nil {
		return "", invalid("%v", err)
	}
	return bitemporal.Micros(t.Add(time.Microsecond)), nil
}

// versionEvents turns new versions into events.
func (a *Alerts) versionEvents(ctx context.Context, l *look, news []store.Row) ([]*event, error) {
	if len(news) == 0 {
		return nil, nil
	}
	prev, err := a.previous(ctx, news)
	if err != nil {
		return nil, err
	}
	lg, err := a.loadFactLog(ctx)
	if err != nil {
		return nil, err
	}
	var out []*event
	for _, v := range news {
		if store.Map(v, "data") == nil {
			continue
		}
		p := prev[store.Str(v, "prev_vid")]
		var evs []*event
		if store.Str(v, "kind") == "entities" {
			evs, err = a.entityEvents(ctx, v, p, l)
		} else {
			evs, err = a.factEvents(ctx, v, p, l, lg)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, evs...)
	}
	return out, nil
}

// previous reads the versions the new ones replaced, by vid.
func (a *Alerts) previous(ctx context.Context, news []store.Row) (map[string]store.Row, error) {
	var ids []any
	for _, v := range news {
		if p := store.Str(v, "prev_vid"); p != "" {
			ids = append(ids, p)
		}
	}
	out := map[string]store.Row{}
	for k := 0; k < len(ids); k += 400 {
		rows, err := a.k.Store().RawRows(ctx, store.Versions, store.Query{Where: expr.In("vid",
			ids[k:min(len(ids), k+400)]...)})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[store.Str(r, "vid")] = r
		}
	}
	return out, nil
}

// factLog is what the fact events read: the applied contradiction links by the fact they ended, and every fact.
type factLog struct {
	links map[string]store.Row
	facts map[string]store.Row
	order []store.Row
}

// loadFactLog reads the links and the facts.
func (a *Alerts) loadFactLog(ctx context.Context) (*factLog, error) {
	links, err := a.k.Links(ctx, "", "applied")
	if err != nil {
		return nil, err
	}
	rows, err := a.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Order: []expr.Order{
		expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	lg := &factLog{links: map[string]store.Row{}, facts: map[string]store.Row{}, order: rows}
	for _, l := range links {
		lg.links[store.Str(l, "b_id")] = l
	}
	for _, r := range rows {
		lg.facts[store.Str(r, "id")] = r
	}
	return lg, nil
}

// fv is one new version of a fact being read: its data, the data before, who wrote it (a person, else empty).
type fv struct {
	v, d, pd store.Row
	by       string
	l        *look
}

// mk makes the one event of a version, keyed by the fact and the version.
func (a *Alerts) mk(ctx context.Context, f *fv, name string, in evIn) ([]*event, error) {
	in.key = store.Str(f.d, "id") + ":" + store.Str(f.v, "vid")
	in.at, in.by = store.Str(f.v, "tx_from"), f.by
	ev, err := a.mkEvent(ctx, name, in, f.l)
	if err != nil {
		return nil, err
	}
	return []*event{ev}, nil
}

// factEvents reads what one new version of a fact says happened.
func (a *Alerts) factEvents(ctx context.Context, v, p store.Row, l *look, lg *factLog) ([]*event, error) {
	d := store.Map(v, "data")
	var pd store.Row
	if p != nil {
		pd = store.Map(p, "data")
	}
	if _, ok := l.o.Property(store.Str(d, "property_id")); !ok {
		return nil, nil
	}
	if as := store.Str(d, "assertion_status"); as != "asserted" && as != "negated" {
		return nil, nil
	}
	f := &fv{v: v, d: d, pd: pd, l: l}
	if store.Str(v, "author_kind") == "human" {
		f.by = store.Str(v, "author")
	}
	return a.transition(ctx, f, lg)
}

// transition reads a fact's change of status between two versions.
func (a *Alerts) transition(ctx context.Context, f *fv, lg *factLog) ([]*event, error) {
	now, was := store.Str(f.d, "status"), store.Str(f.pd, "status")
	switch {
	case was == "committed":
		return a.fromCommitted(ctx, f, now, lg)
	case now != "committed":
		return nil, nil
	case was == "superseded":
		return a.mk(ctx, f, "restored", evIn{fact: f.d})
	case was == "" || was == "pending":
		return a.mk(ctx, f, "added", evIn{fact: f.d})
	}
	return nil, nil
}

// fromCommitted reads what happened to a fact that was current: it ended, was withdrawn or was edited.
func (a *Alerts) fromCommitted(ctx context.Context, f *fv, now string, lg *factLog) ([]*event, error) {
	switch now {
	case "superseded":
		return a.ended(ctx, f, lg)
	case "retracted":
		return a.mk(ctx, f, "removed", evIn{fact: f.d, more: map[string]any{"how": "source deleted"}})
	case "rejected":
		return a.mk(ctx, f, "removed", evIn{fact: f.d, more: map[string]any{"how": "rejected"}})
	case "committed":
		return a.edited(ctx, f)
	}
	return nil, nil
}

// edited reads a committed fact that stays committed: a corrected value, or a new end set by a person.
func (a *Alerts) edited(ctx context.Context, f *fv) ([]*event, error) {
	changed := f.otherObject()
	for _, k := range []string{"value_norm", "property_id", "assertion_status"} {
		changed = changed || !reflect.DeepEqual(f.d[k], f.pd[k])
	}
	if changed {
		return a.mk(ctx, f, "corrected", evIn{fact: f.pd, other: f.d})
	}
	vt := store.Str(f.d, "valid_to")
	if vt != "" && vt != store.Str(f.pd, "valid_to") && f.by != "" {
		return a.mk(ctx, f, "dated", evIn{fact: f.d})
	}
	return nil, nil
}

// otherObject tells whether a fact points at another thing than before. Merging two entities, or taking that back,
// moves the facts of one to the other and says nothing new about them.
func (f *fv) otherObject() bool {
	now, was := store.Str(f.d, "object_id"), store.Str(f.pd, "object_id")
	if now == was || strings.HasPrefix(store.Str(f.v, "reason"), "undo the merge of ") {
		return false
	}
	return f.l.resolveEntity("entity", now) != f.l.resolveEntity("entity", was)
}

// sameValue tells whether two facts point at the same object or value.
func sameValue(x, y store.Row) bool {
	return reflect.DeepEqual(x["object_id"], y["object_id"]) && reflect.DeepEqual(x["value_norm"], y["value_norm"])
}

// ended reads a fact that stopped being current: retired by a newer source, denied, replaced or simply over.
func (a *Alerts) ended(ctx context.Context, f *fv, lg *factLog) ([]*event, error) {
	d, reason := f.d, store.Str(f.v, "reason")
	if reason == ExpiredReason {
		return nil, nil
	}
	if l := lg.links[store.Str(d, "id")]; l != nil {
		return a.mk(ctx, f, "retired", evIn{fact: d, other: lg.facts[store.Str(l, "a_id")], more: map[string]any{
			"reason": l["reason"], "detail": l["detail"], "link_id": l["id"]}})
	}
	same := lg.sameOf(d)
	if strings.Contains(reason, "denied") {
		return a.mk(ctx, f, "retired", evIn{fact: d, other: latestDenial(same, d), more: map[string]any{
			"reason": "denial", "detail": "denied later"}})
	}
	if nxt := nextValue(same, d); nxt != nil && f.l.isKey(store.Str(d, "property_id")) {
		return a.mk(ctx, f, "replaced", evIn{fact: d, other: nxt})
	}
	vt := store.Str(d, "valid_to")
	kind := "change"
	if vt != "" && !dayOf(vt).Before(dayOf(store.Str(f.v, "tx_from")).Add(-7*24*time.Hour)) {
		kind = "expiry"
	}
	return a.mk(ctx, f, "ended", evIn{fact: d, more: map[string]any{"kind": kind}})
}

// sameOf lists the other facts of the same subject and property.
func (lg *factLog) sameOf(d store.Row) []store.Row {
	var same []store.Row
	for _, x := range lg.order {
		if store.Str(x, "id") != store.Str(d, "id") && store.Str(x, "subject_id") == store.Str(d, "subject_id") &&
			store.Str(x, "property_id") == store.Str(d, "property_id") {
			same = append(same, x)
		}
	}
	return same
}

// latestDenial is the newest denial of the same value, nil when there is none.
func latestDenial(same []store.Row, d store.Row) store.Row {
	var neg store.Row
	for _, x := range same {
		if store.Str(x, "assertion_status") == "negated" && sameValue(x, d) &&
			(neg == nil || store.Str(x, "created_at") > store.Str(neg, "created_at")) {
			neg = x
		}
	}
	return neg
}

// nextValue is the earliest other value of the same property that starts where the ended fact stops.
func nextValue(same []store.Row, d store.Row) store.Row {
	var best store.Row
	for _, x := range same {
		vf, vt := store.Str(x, "valid_from"), store.Str(d, "valid_to")
		st := store.Str(x, "status")
		if store.Str(x, "assertion_status") != "asserted" || (st != "committed" && st != "superseded") ||
			vf == "" || vt == "" || vf < vt || sameValue(x, d) {
			continue
		}
		if best == nil || vf < store.Str(best, "valid_from") {
			best = x
		}
	}
	return best
}

// entityEvents reads what one new version of an entity says happened: a merge, a new name or a new class.
func (a *Alerts) entityEvents(ctx context.Context, v, p store.Row, l *look) ([]*event, error) {
	d := store.Map(v, "data")
	if p == nil || store.Map(p, "data") == nil {
		return nil, nil
	}
	pd := store.Map(p, "data")
	by := ""
	if store.Str(v, "author_kind") == "human" {
		by = store.Str(v, "author")
	}
	in := evIn{entityID: store.Str(d, "id"), key: store.Str(d, "id") + ":" + store.Str(v, "vid"),
		at: store.Str(v, "tx_from"), by: by}
	name, was := store.Str(d, "name"), store.Str(pd, "name")
	switch {
	case store.Str(d, "status") == "merged" && store.Str(pd, "status") != "merged":
		into := "another entity"
		if e := l.resolve(store.Str(d, "merged_into")); e != nil {
			into = store.Str(e, "name")
		}
		in.more = map[string]any{"title": was + " was merged into " + into, "was": was}
		ev, err := a.mkEvent(ctx, "merged", in, l)
		if err != nil {
			return nil, err
		}
		ev.watchIDs = map[string]bool{store.Str(d, "id"): true}
		return []*event{ev}, nil
	case name != was:
		in.more = map[string]any{"title": was + " is now called " + name, "was": was, "now": name}
		return a.single(ctx, "renamed", in, l)
	case store.Str(d, "class_id") != store.Str(pd, "class_id"):
		from, to := l.classLabel(store.Str(pd, "class_id")), l.classLabel(store.Str(d, "class_id"))
		in.more = map[string]any{"title": name + " moved from " + from + " to " + to, "was": from, "now": to}
		return a.single(ctx, "retyped", in, l)
	}
	return nil, nil
}

// single makes one event.
func (a *Alerts) single(ctx context.Context, name string, in evIn, l *look) ([]*event, error) {
	ev, err := a.mkEvent(ctx, name, in, l)
	if err != nil {
		return nil, err
	}
	return []*event{ev}, nil
}

// classLabel is a class's label, else its id ("None" for none, as Python writes it).
func (l *look) classLabel(id string) string {
	if c, ok := l.o.Class(id); ok {
		return c.Label
	}
	if id == "" {
		return "None"
	}
	return id
}
