// Who is on the team of a namespace, as the access domain knows it, and the team of the alerts domain, over the review
// domain.

package core

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// members is the review domain's Team port over the access domain.
type members struct{ d *Domains }

// Members lists who can read a namespace.
func (m members) Members(ctx context.Context, s scope.Scope) ([]review.Member, error) {
	team, err := m.d.Access.Team(ctx, s.Tenant, s.Namespace)
	out := make([]review.Member, len(team))
	for i, t := range team {
		out[i] = review.Member(t)
	}
	return out, err
}

// reviewTeam is the alerts domain's Team port over the review domain's team tables.
type reviewTeam struct {
	R *review.Review
}

var _ alerts.Team = reviewTeam{}

// bind returns review bound to the context's scope.
func (t reviewTeam) bind(ctx context.Context) (*review.Review, error) {
	return t.R.For(ctx, scope.Of(ctx))
}

// Members lists the team by name.
func (t reviewTeam) Members(ctx context.Context) ([]alerts.Member, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Members(ctx)
	if err != nil {
		return nil, err
	}
	var out []alerts.Member
	for _, m := range rows {
		out = append(out, alerts.Member{Name: m.Name})
	}
	return out, nil
}

// Tagged returns the ACCEPTED and REVIEWED tags by target.
func (t reviewTeam) Tagged(ctx context.Context) (map[string]alerts.Tag, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.ReviewTags, store.Query{Where: expr.In("tag", "ACCEPTED", "REVIEWED")})
	if err != nil {
		return nil, err
	}
	out := map[string]alerts.Tag{}
	for _, row := range rows {
		out[store.Str(row, "target_id")] = alerts.Tag{Tag: store.Str(row, "tag"), By: store.Str(row, "by")}
	}
	return out, nil
}

// Assigned returns the open assignments: target to assignees.
func (t reviewTeam) Assigned(ctx context.Context) (map[string][]string, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.Assignments, store.Query{Where: expr.Eq("status", "open")})
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, a := range rows {
		id := store.Str(a, "target_id")
		out[id] = append(out[id], store.Str(a, "assignee"))
	}
	return out, nil
}

// Owners returns the owner of each owned class or property.
func (t reviewTeam) Owners(ctx context.Context) (map[string]string, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.Owners, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, o := range rows {
		out[store.Str(o, "target_id")] = store.Str(o, "owner")
	}
	return out, nil
}

// Notify stores an unread notification and returns its id.
func (t reviewTeam) Notify(ctx context.Context, n alerts.Notification) (string, error) {
	r, err := t.bind(ctx)
	if err != nil {
		return "", err
	}
	row := store.Row{"member": n.Member, "kind": n.Kind, "text": n.Text, "link": n.Link, "actor": n.Actor,
		"read": n.Read}
	if n.ID != "" {
		row["id"] = n.ID
	}
	return r.Store().Insert(ctx, review.Notifications, row)
}

// ReadState returns whether each known notification was read.
func (t reviewTeam) ReadState(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	r, err := t.bind(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.Notifications, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	for _, n := range rows {
		out[store.Str(n, "id")] = store.Bool(n, "read")
	}
	return out, nil
}

// MarkRead marks notifications read and returns how many were unread.
func (t reviewTeam) MarkRead(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	r, err := t.bind(ctx)
	if err != nil {
		return 0, err
	}
	return r.Store().Update(ctx, review.Notifications, expr.And(expr.In("id", ids...), expr.Eq("read", false)), "",
		store.Row{"read": true})
}

// Event appends to the team's event feed.
func (t reviewTeam) Event(ctx context.Context, kind, actor, text, link, targetID string) error {
	r, err := t.bind(ctx)
	if err != nil {
		return err
	}
	_, err = r.Store().Insert(ctx, review.Events, store.Row{"kind": kind, "actor": actor, "text": text, "link": link,
		"target_id": targetID})
	return err
}
