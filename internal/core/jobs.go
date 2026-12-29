// Core's own jobs, and the worker that runs them.

package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// JobHandlers are the handlers of core's own jobs by kind: reading a dropped file into the document store, learning
// from a document, copying a namespace, loading a sample, asking a question of an answer test, running a rule, checking
// and writing live documents, reading documents for clusters and keeping pinned clusters and records current, drafting
// taxonomies and filing documents under them, and erasing a tenant. Their model calls wait longer for a turn than those
// of a person.
func (d *Domains) JobHandlers() map[string]jobs.Handler {
	out := map[string]jobs.Handler{ingest.JobKind: d.ReadUpload,
		extraction.JobKind: d.onFreshSearch(d.Extraction.Handle),
		namespaces.JobKind: d.Namespaces.Copy, namespaces.SampleKind: d.Namespaces.Load,
		answertests.JobKind: d.onFreshSearch(d.Tests.Handle), rules.JobKind: d.Rules.Handle, EraseKind: d.eraseTenant,
		livedocs.CheckKind: d.onFreshSearch(d.LiveDocs.Check), livedocs.WriteKind: d.onFreshSearch(d.LiveDocs.Handle),
		clusters.ReadKind: d.Clusters.Read, clusters.FollowKind: d.Clusters.Follow,
		clusters.NameKind: d.Clusters.Name, clusters.LabelKind: d.Clusters.Label,
		records.FollowKind: d.Records.Follow, taxonomies.FollowKind: d.Taxonomies.Follow}
	for kind, h := range out {
		out[kind] = func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
			return h(port.WithPatience(ctx, port.LongPatience), j)
		}
	}
	return out
}

// Worker runs core's own jobs until ctx ends, and follows the document store when it is not core's own.
func (d *Domains) Worker(ctx context.Context) error {
	if d.Docs.Store.Name() != ingest.StoreName {
		go d.followOther(ctx)
	}
	if err := d.ResumeRules(ctx); err != nil {
		slog.WarnContext(ctx, "going on with rules", "error", err)
	}
	w := &jobs.Worker{Store: d.Jobs, Kinds: slices.Sorted(maps.Keys(d.JobHandlers())), Handler: d.Run}
	return w.Run(ctx)
}

// Run is the handler of core's own jobs.
func (d *Domains) Run(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	h, ok := d.JobHandlers()[j.Kind]
	if !ok {
		return nil, jobs.Fatal(fmt.Errorf("no handler for jobs of kind %s", j.Kind))
	}
	return h(ctx, j)
}

// ReadUpload is the handler of ingest.parse jobs. A file whose text is known but was never read is tried again.
func (d *Domains) ReadUpload(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	if err := d.Search.Touch(ctx, j.Scope); err != nil {
		return nil, err
	}
	raw, err := d.Ingest.Handle(ctx, j)
	if err != nil {
		return nil, err
	}
	var out ingest.Outcome
	if err := json.Unmarshal(raw, &out); err != nil || out.DocumentID == "" {
		return raw, err
	}
	return raw, d.learnFrom(scope.With(ctx, j.Scope), out.DocumentID, strconv.FormatInt(j.ID, 10))
}
