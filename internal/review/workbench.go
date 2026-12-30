// What the workbench's team screens read beside the queue and the threads (team.py): saved views, the label and
// link of any target, the conflict groups behind the conflicts screen, and a notification on someone's behalf.

package review

import (
	"context"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// savedViews are the saved views: a screen's filters under a name, for their owner or for the whole team.
var savedViews = &store.Table{Name: "team_views", Defaults: store.Row{"shared": false}, Columns: store.Cols(
	"id", store.Text, "name", store.Text, "view", store.Text, "query", store.JSON, "owner", store.Text,
	"shared", store.Boolean, "created_at", store.Stamp)}

// Views lists the views an actor sees, by name: the shared ones and their own.
func (r *Review) Views(ctx context.Context, actor string) ([]store.Row, error) {
	rows, err := r.st.Rows(ctx, savedViews, store.Query{})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool { return store.Str(rows[i], "name") < store.Str(rows[j], "name") })
	out := []store.Row{}
	for _, v := range rows {
		if store.Bool(v, "shared") || store.Str(v, "owner") == actor {
			out = append(out, v)
		}
	}
	return out, nil
}

// SaveView keeps a view. Empty query values and the offset are left out.
func (r *Review) SaveView(ctx context.Context, name, view string, query map[string]any, shared bool,
	actor string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fault.Invalid("give the view a name")
	}
	q := map[string]any{}
	for k, v := range query {
		if v == nil || v == "" || k == "offset" {
			continue
		}
		q[k] = v
	}
	return r.st.Insert(ctx, savedViews, store.Row{"name": strings.TrimSpace(name), "view": view, "query": q,
		"owner": actor, "shared": shared})
}

// DeleteView deletes a view. Only its owner or a steward may.
func (r *Review) DeleteView(ctx context.Context, id, actor string, steward bool) error {
	v, err := r.st.Get(ctx, savedViews, id)
	if err != nil {
		return err
	}
	if v == nil {
		return fault.Missing(id)
	}
	if store.Str(v, "owner") != actor && !steward {
		return fault.Forbidden("only its owner or a steward can delete a shared view")
	}
	_, err = r.st.Delete(r.acting(ctx, actor, "delete saved view"), savedViews, expr.Eq("id", id))
	return err
}

// Describer reads the graph once and returns what names any target a comment, assignment or notification can
// point at: its label and its link.
func (r *Review) Describer(ctx context.Context) (func(kind, id string) (string, string, error), error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	return func(kind, id string) (string, string, error) { return r.describe(ctx, v, kind, id) }, nil
}

// ConflictGroups are the groups behind the conflicts screen: several current values where a property takes one,
// a statement both asserted and denied, up to limit pairs of entities that look like one, and the classes and
// properties that may be one.
type ConflictGroups struct {
	Values         [][]store.Row
	Contradictions [][]store.Row
	Duplicates     []DupPair
	Schema         []SchemaPair
}

// ConflictList reads the conflict groups.
func (r *Review) ConflictList(ctx context.Context, limit int) (*ConflictGroups, error) {
	ctx = r.bound(ctx)
	v, err := r.look(ctx)
	if err != nil {
		return nil, err
	}
	_, liveRows, err := r.liveFacts(ctx)
	if err != nil {
		return nil, err
	}
	many, both := valueConflicts(ctx, liveRows, v.o)
	dups, err := r.dupPairs(ctx, v, limit)
	if err != nil {
		return nil, err
	}
	if dups == nil {
		dups = []DupPair{}
	}
	near, err := r.schemaPairs(ctx, v, liveRows)
	if err != nil {
		return nil, err
	}
	return &ConflictGroups{Values: many, Contradictions: both, Duplicates: dups, Schema: near}, nil
}

// Notify tells a member something, unless the member did it or is not on the team.
func (r *Review) Notify(ctx context.Context, member, kind, text, link, actor string) error {
	return r.notify(r.bound(ctx), member, kind, text, link, actor)
}
