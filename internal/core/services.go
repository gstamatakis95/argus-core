// The Connect handlers of every open domain, for rpc.Server.

package core

import (
	"net/http"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1/accessv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/alerts/v1/alertsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/rules/v1/rulesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
)

// Mounts returns the Connect handler of every domain.
func (d *Domains) Mounts() []rpc.Mount {
	return []rpc.Mount{
		d.Settings.Mount(),
		d.LLM.Mount,
		d.Registry.Mount(),
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return ingestv1connect.NewIngestServiceHandler(&ingest.Handler{G: d.Ingest},
				append(opts, connect.WithReadMaxBytes(maxDocument()))...)
		},
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return knowledgev1connect.NewKnowledgeServiceHandler(&knowledge.Handler{K: d.Knowledge}, opts...)
		},
		d.Extraction.Mount(),
		(&review.Handler{R: d.Review}).Mount(),
		(&search.Handler{S: d.Search}).Mount,
		(&ask.Handler{S: d.Search, Gen: d.Gen, Loop: d.loop(), Infer: logic{d: d}, Docs: writings{d},
			Extra: d.toolsets()}).Mount,
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return alertsv1connect.NewAlertsServiceHandler(&alerts.Handler{A: d.Alerts}, opts...)
		},
		(&align.Service{Al: d.Aligner, Edits: takenOver{d}}).Mount(),
		d.Reasoner.Mount(),
		(&namespaces.Handler{S: d.Namespaces}).Mount,
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			opts = append(opts, connect.WithInterceptors(service.Observe()))
			return accessv1connect.NewAccessServiceHandler(d.Access, opts...)
		},
		(&answertests.Handler{S: d.Tests}).Mount,
		(&livedocs.Handler{S: d.LiveDocs}).Mount,
		(&clusters.Handler{S: d.Clusters}).Mount,
		(&records.Handler{S: d.Records}).Mount,
		(&taxonomies.Handler{S: d.Taxonomies}).Mount,
		func(opts ...connect.HandlerOption) (string, http.Handler) {
			return rulesv1connect.NewRulesServiceHandler(&rules.Handler{R: d.Rules}, opts...)
		},
	}
}

// besideFile is the room a message has for what goes with its file, 4 MB.
const besideFile = 4 << 20

// maxDocument is the largest message with a document in it: a file of the size this deployment takes, written as JSON.
// A namespace that takes larger ones gets them through Upload, in chunks.
func maxDocument() int {
	st := kset.Defaults()
	kset.Merge(st, kset.Current().Deployment, kset.LayerDeployment, nil)
	return max(rpc.MaxMessage, besideFile+2*int(st.GetUploads().GetMaxMb())<<20)
}
