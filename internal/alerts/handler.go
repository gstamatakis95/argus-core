// The argus.alerts.v1.AlertsService handler: each call is bound to its scope (the request's, else the call's) and
// to its person (the request's member_id, else the caller, else "reviewer" as in the Python routes). Listing and
// counting first look for changes when anything was written, as the Python routes do.

package alerts

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect"

	alertsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/alerts/v1/alertsv1connect"
	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// StreamPoll is how often Stream looks for new alerts.
var StreamPoll = time.Second

// Handler serves AlertsService over an Alerts.
type Handler struct {
	A *Alerts
}

var _ alertsv1connect.AlertsServiceHandler = (*Handler)(nil)

// codeOf maps domain errors to Connect codes.
func codeOf(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, ErrForbidden):
		return connect.NewError(connect.CodePermissionDenied, err)
	case errors.Is(err, store.ErrReadOnlyView):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return err
}

// bind returns the domain for the request's scope, else the call's, else its own.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Alerts, error) {
	s, ok := scope.From(ctx)
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		var err error
		if s, err = scope.New(sc.GetTenant(), sc.GetNamespace()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		ok = true
	}
	if !ok {
		return h.A, nil
	}
	return h.A.For(ctx, s)
}

// who is the person a call is for.
func who(ctx context.Context, member string) string {
	if member != "" {
		return member
	}
	if p, ok := access.PrincipalOf(ctx); ok && p.Subject != "" {
		return p.Subject
	}
	return "reviewer"
}

// caller returns the domain for a call, and the name of the person it is for as the team has it.
func (h *Handler) caller(ctx context.Context, sc *commonv1.Scope, member string) (*Alerts, string, error) {
	a, err := h.bind(ctx, sc)
	if err != nil {
		return nil, "", err
	}
	actor, err := a.Person(ctx, who(ctx, member))
	return a, actor, err
}

// readerKey marks the context of a caller who may not change the graph.
type readerKey struct{}

// WithReader returns a context whose caller may read and not change the graph, for a host that knows the roles of its
// callers and has no Authorizer.
func WithReader(ctx context.Context) context.Context {
	return context.WithValue(ctx, readerKey{}, true)
}

// mayMove refuses a scan from another moment to a caller who may not change the graph: it can raise alerts for
// everybody before their day.
func (a *Alerts) mayMove(ctx context.Context, o ScanOptions) error {
	if !o.moved() {
		return nil
	}
	s := a.st.Scope()
	ok, why, err := access.May(ctx, access.ReviewDecide, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}
	if !ok {
		return forbidden(why)
	}
	if ctx.Value(readerKey{}) != nil {
		return forbidden(moveNeeds)
	}
	return nil
}

// reply wraps a message, or maps the error.
func reply[T any](m *T, err error) (*connect.Response[T], error) {
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(m), nil
}

// Watch makes or replaces the caller's watch on a target, or changes one by id.
func (h *Handler) Watch(ctx context.Context, r *connect.Request[alertsv1.PutWatchRequest]) (
	*connect.Response[alertsv1.WatchDef], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetWatch().GetMemberId())
	if err != nil {
		return nil, err
	}
	w := r.Msg.GetWatch()
	var row store.Row
	if w.GetId() != "" {
		row, err = a.PatchWatch(ctx, actor, w.GetId(), patchOf(w, r.Msg.GetFields()))
	} else {
		row, err = a.Watch(ctx, actor, WatchIn{Kind: w.GetTargetKind(), ID: w.GetTargetId(), Scope: w.GetScope(),
			Properties: w.GetProperties(), Kinds: w.GetKinds()})
	}
	if err != nil {
		return nil, codeOf(err)
	}
	return reply(watchOf(row), nil)
}

// patchOf reads the fields of a watch change.
func patchOf(w *alertsv1.WatchDef, fields []string) WatchPatch {
	set := map[string]bool{}
	for _, f := range fields {
		set[f] = true
	}
	all := len(fields) == 0
	var p WatchPatch
	if set["scope"] || (all && w.GetScope() != "") {
		s := w.GetScope()
		p.Scope = &s
	}
	if set["properties"] || (all && len(w.GetProperties()) > 0) {
		ps := w.GetProperties()
		p.Properties = &ps
	}
	if set["kinds"] || (all && len(w.GetKinds()) > 0) {
		ks := w.GetKinds()
		p.Kinds = &ks
	}
	return p
}

// Unwatch removes one of the caller's watches.
func (h *Handler) Unwatch(ctx context.Context, r *connect.Request[alertsv1.UnwatchRequest]) (
	*connect.Response[alertsv1.UnwatchResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	err = a.Unwatch(ctx, actor, r.Msg.GetId())
	return reply(&alertsv1.UnwatchResponse{Removed: r.Msg.GetId()}, err)
}

// ListWatches lists the caller's watches, newest first.
func (h *Handler) ListWatches(ctx context.Context, r *connect.Request[alertsv1.ListWatchesRequest]) (
	*connect.Response[alertsv1.ListWatchesResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	rows, err := a.MyWatches(ctx, actor)
	out := &alertsv1.ListWatchesResponse{}
	for _, w := range rows {
		out.Watches = append(out.Watches, watchOf(w))
	}
	return reply(out, err)
}

// Watching says who watches a target.
func (h *Handler) Watching(ctx context.Context, r *connect.Request[alertsv1.WatchingRequest]) (
	*connect.Response[alertsv1.WatchingResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	got, err := a.Watching(ctx, actor, r.Msg.GetKind(), r.Msg.GetId())
	if err != nil {
		return nil, codeOf(err)
	}
	out := &alertsv1.WatchingResponse{Others: got.Others, Member: got.Member}
	if got.Watch != nil {
		out.Watch = watchOf(got.Watch)
	}
	for _, p := range got.Properties {
		out.Properties = append(out.Properties, &alertsv1.KeyProperty{Id: p.ID, Label: p.Label, Key: p.Key,
			Facts: int32(p.Facts)})
	}
	return reply(out, nil)
}

// ListAlerts looks for changes, then returns a page of the caller's alerts with the counts.
func (h *Handler) ListAlerts(ctx context.Context, r *connect.Request[alertsv1.ListAlertsRequest]) (
	*connect.Response[alertsv1.ListAlertsResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	if _, err := a.Scan(ctx, ScanOptions{IfChanged: true}); err != nil {
		return nil, codeOf(err)
	}
	size, off := pageOf(r.Msg.GetPage())
	got, err := a.List(ctx, actor, ListQuery{Kind: r.Msg.GetKind(), State: r.Msg.GetState(),
		EntityID: r.Msg.GetEntityId(), Limit: size, Offset: off})
	if err != nil {
		return nil, codeOf(err)
	}
	c := got.Counts
	out := &alertsv1.ListAlertsResponse{Unread: int32(c.Unread), Watches: int32(got.Watches), Member: got.Member,
		Counts: &alertsv1.Counts{All: int32(c.Open["all"]), Contradiction: int32(c.Open["contradiction"]),
			Expiry: int32(c.Open["expiry"]), Change: int32(c.Open["change"]), Done: int32(c.Done),
			Snoozed: int32(c.Snoozed)},
		Page: &commonv1.PageResponse{Total: int64(got.Total)}}
	if next := off + len(got.Items); next < got.Total {
		out.Page.Next = itoa(next)
	}
	for _, row := range got.Items {
		out.Alerts = append(out.Alerts, alertOf(row))
	}
	return reply(out, nil)
}

// SetState opens, closes, reads or snoozes one of the caller's alerts and returns it.
func (h *Handler) SetState(ctx context.Context, r *connect.Request[alertsv1.SetStateRequest]) (
	*connect.Response[alertsv1.Alert], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	m := r.Msg
	switch m.GetState() {
	case "read":
		if _, err = a.one(ctx, actor, m.GetId()); err == nil {
			_, err = a.MarkRead(ctx, actor, []string{m.GetId()})
		}
	case "snoozed":
		_, err = a.Snooze(ctx, actor, m.GetId(), snoozeDays(m))
	default:
		err = a.SetState(ctx, actor, m.GetId(), m.GetState())
	}
	if err != nil {
		return nil, codeOf(err)
	}
	row, err := a.Get(ctx, actor, m.GetId())
	if err != nil {
		return nil, codeOf(err)
	}
	return reply(alertOf(row), nil)
}

// snoozeDays is the days of a snooze: snooze_days, else the days until snooze_until rounded up, else one.
func snoozeDays(m *alertsv1.SetStateRequest) int {
	if m.SnoozeDays != nil {
		return int(m.GetSnoozeDays())
	}
	if m.GetSnoozeUntil() != nil {
		d := time.Until(m.GetSnoozeUntil().AsTime())
		if d <= 0 {
			return 0
		}
		return int((d + 24*time.Hour - time.Nanosecond) / (24 * time.Hour))
	}
	return 1
}

// Stream sends the caller's alerts as they are raised, looking for changes every StreamPoll, until the call ends.
func (h *Handler) Stream(ctx context.Context, r *connect.Request[alertsv1.StreamRequest],
	st *connect.ServerStream[alertsv1.Alert]) error {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return err
	}
	since := store.Now()
	sent := map[string]bool{}
	for {
		if _, err := a.Scan(ctx, ScanOptions{IfChanged: true}); err != nil {
			return codeOf(err)
		}
		rows, err := a.mine(ctx, actor, expr.Ge("created_at", since))
		if err != nil {
			return codeOf(err)
		}
		for i := len(rows) - 1; i >= 0; i-- {
			if id := store.Str(rows[i], "id"); !sent[id] {
				sent[id] = true
				if err := st.Send(alertOf(rows[i])); err != nil {
					return err
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(StreamPoll):
		}
	}
}

// Scan looks for changes now. Looking from another moment needs the right to change the graph.
func (h *Handler) Scan(ctx context.Context, r *connect.Request[alertsv1.ScanRequest]) (
	*connect.Response[alertsv1.ScanResponse], error) {
	a, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	m := r.Msg
	o := ScanOptions{Today: m.GetToday(), Since: m.GetSince(), Skip: m.GetSkip(), IfChanged: m.GetIfChanged()}
	if err := a.mayMove(ctx, o); err != nil {
		return nil, codeOf(err)
	}
	got, err := a.Scan(ctx, o)
	out := &alertsv1.ScanResponse{Events: int32(got.Events), Alerts: int32(got.Alerts), Skipped: got.Skipped,
		ByKind: map[string]int32{}}
	for k, v := range got.ByKind {
		out.ByKind[k] = int32(v)
	}
	return reply(out, err)
}

// Count looks for changes, then returns the caller's open and unread counts and the newest unread.
func (h *Handler) Count(ctx context.Context, r *connect.Request[alertsv1.CountRequest]) (
	*connect.Response[alertsv1.CountResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	if _, err := a.Scan(ctx, ScanOptions{IfChanged: true}); err != nil {
		return nil, codeOf(err)
	}
	open, unread, latest, err := a.Count(ctx, actor)
	out := &alertsv1.CountResponse{Open: int32(open), Unread: int32(unread)}
	for _, row := range latest {
		out.Latest = append(out.Latest, &alertsv1.Alert{Id: store.Str(row, "id"), Kind: store.Str(row, "kind"),
			Title: store.Str(row, "title"), At: tsOf(store.Str(row, "created_at"))})
	}
	return reply(out, err)
}

// MarkRead reads the caller's alerts.
func (h *Handler) MarkRead(ctx context.Context, r *connect.Request[alertsv1.MarkReadRequest]) (
	*connect.Response[alertsv1.MarkReadResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	n, err := a.MarkRead(ctx, actor, r.Msg.GetIds())
	return reply(&alertsv1.MarkReadResponse{Read: int32(n)}, err)
}

// DoneAll closes the caller's open alerts.
func (h *Handler) DoneAll(ctx context.Context, r *connect.Request[alertsv1.DoneAllRequest]) (
	*connect.Response[alertsv1.DoneAllResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	n, err := a.DoneAll(ctx, actor, r.Msg.GetIds())
	return reply(&alertsv1.DoneAllResponse{Done: int32(n)}, err)
}

// Extend keeps a fact that ended or is about to.
func (h *Handler) Extend(ctx context.Context, r *connect.Request[alertsv1.ExtendRequest]) (
	*connect.Response[alertsv1.ExtendResponse], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	fid, vt, err := a.Extend(ctx, actor, r.Msg.GetId(), r.Msg.GetValidTo())
	return reply(&alertsv1.ExtendResponse{FactId: fid, ValidTo: vt}, err)
}

// GetPrefs returns the caller's preferences.
func (h *Handler) GetPrefs(ctx context.Context, r *connect.Request[alertsv1.GetPrefsRequest]) (
	*connect.Response[alertsv1.Prefs], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	p, err := a.GetPrefs(ctx, actor)
	return reply(prefsOf(p), err)
}

// PutPrefs changes the caller's preferences.
func (h *Handler) PutPrefs(ctx context.Context, r *connect.Request[alertsv1.PutPrefsRequest]) (
	*connect.Response[alertsv1.Prefs], error) {
	a, actor, err := h.caller(ctx, r.Msg.GetScope(), r.Msg.GetMemberId())
	if err != nil {
		return nil, err
	}
	m := r.Msg
	in := PrefsIn{Reviewed: m.Reviewed, Assigned: m.Assigned, Owned: m.Owned}
	if m.SoonDays != nil {
		d := int(m.GetSoonDays())
		in.SoonDays = &d
	}
	p, err := a.SetPrefs(ctx, actor, in)
	return reply(prefsOf(p), err)
}
