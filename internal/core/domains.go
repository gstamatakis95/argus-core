// Package core is every domain in one process: it opens them over one database, wires their ports to each other, and
// holds what needs more than one of them, such as the jobs, the agent tools, the graph as RDF and the clones of a
// namespace. It knows no HTTP routes. internal/rest and package server put it on the network.
package core

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/access/service"
	accessstore "github.com/gstamatakis95/argus-knowledge-base/internal/access/store"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/adapters" // the databases a URL can name
	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/align"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docsearch"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/ontoview"
	"github.com/gstamatakis95/argus-knowledge-base/internal/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/graphpg"
	core "github.com/gstamatakis95/argus-knowledge-base/internal/search/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/internal/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search/opensearch"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// Options are the choices of one process.
type Options struct {
	URL         string             // the Postgres URL every schema lives in
	Version     string             // the version of the program, noted beside what it changes in the tables
	Config      config.Config      // what the operator decided, the standard setup without a model when zero
	SettingsTTL time.Duration      // how long a namespace's settings are cached
	Blobs       blob.Store         // where dropped files wait, the folder of Config or one under the temp dir when nil
	LLM         *llmgateway.Domain // the LLM Gateway, built from Config and Models when nil
	Models      []port.Provider    // model providers of the host, next to those of Config
	Documents   documents.Store    // the documents facts are read from, core's own when nil
	Secrets     secrets.Store      // where the secrets of connections are, sealed in the database when nil
	Index       search.Index       // where search documents live, what Config says when nil
	Reranker    rerank.Reranker    // what the reranker "service" asks, the one of Config when nil
}

// Domains is every domain of one process, bound to the default scope, each binds to a call's scope itself.
type Domains struct {
	dbs        []db.DB
	Jobs       jobs.Store
	Settings   *settings.Service
	RegStore   *store.Store
	Registry   *registry.Service
	Reasoner   *reasoner.Service
	Namespaces *namespaces.Service
	Ingest     *ingest.Ingest
	Docs       docs.Reader // the documents the knowledge layer reads
	Knowledge  *knowledge.Knowledge
	Review     *review.Review
	Extraction *extraction.Service
	Search     *search.Service
	Alerts     *alerts.Alerts
	Aligner    *align.Aligner
	Tests      *answertests.Service
	Rules      *rules.Rules
	Access     *service.Service
	LiveDocs   *livedocs.Service
	Clusters   *clusters.Service
	Records    *records.Service
	Taxonomies *taxonomies.Service
	followers  *followers // take what a save started
	checkers   *followers // have live documents, pinned clusters, records and taxonomies checked after a save
	LLM        *llmgateway.Domain
	Gen        port.Generator
	Views      tool.Set // the agent tools that answer with what the workbench shows, none when nil

	accessStore accessstore.Store
	searchDB    db.DB
	blobs       blob.Store
}

// Close closes every database pool.
func (d *Domains) Close() {
	d.followers.stop()
	d.checkers.stop()
	if d.Jobs != nil {
		d.Jobs.Close()
	}
	if d.accessStore != nil {
		d.accessStore.Close()
	}
	for _, x := range d.dbs {
		x.Close()
	}
}

// open opens one schema and keeps its pool to close.
func (d *Domains) open(ctx context.Context, url, schema string) (db.DB, error) {
	x, err := db.Open(ctx, url, schema)
	if err != nil {
		return nil, err
	}
	d.dbs = append(d.dbs, x)
	return x, nil
}

// Open brings the database up to date, opens every domain over it and wires their ports.
func Open(ctx context.Context, o Options) (*Domains, error) {
	if o.URL == "" {
		return nil, db.ErrNoURL
	}
	d := &Domains{}
	d.followers = newFollowers("rules", "starting rules", d.followRules)
	d.checkers = newFollowers("documents", "checking live documents, pinned clusters, records and taxonomies",
		d.checkDocuments)
	d.checkers.rest = checkRest
	if err := db.Upgrade(ctx, o.URL, o.Version, Parts()); err != nil {
		return nil, err
	}
	if err := d.openAll(ctx, o); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// openAll opens the domains in dependency order.
func (d *Domains) openAll(ctx context.Context, o Options) error {
	steps := []func(context.Context, Options) error{d.openJobs, d.openSettings, d.openLLM, d.openIndexOf(&o),
		d.openRegistry, d.openExtraction, d.openSearch, d.openAlerts, d.openReasoner, d.openLiveDocs, d.openClusters,
		d.openRecords, d.openTaxonomies, d.openNamespaces, d.openAccess, d.openAnswerTests, d.openRules, d.openSamples}
	for _, step := range steps {
		if err := step(ctx, o); err != nil {
			return err
		}
	}
	return nil
}

// migrated opens a schema and applies its migrations.
func (d *Domains) migrated(ctx context.Context, url, schema string, own []fs.FS) (db.DB, error) {
	x, err := d.open(ctx, url, schema)
	if err != nil {
		return nil, err
	}
	if err := x.Migrate(ctx, own...); err != nil {
		return nil, err
	}
	return x, nil
}

// openJobs opens the job queue.
func (d *Domains) openJobs(ctx context.Context, o Options) error {
	j, err := jobs.Open(ctx, o.URL)
	if err != nil {
		return err
	}
	d.Jobs = j
	return nil
}

// openSettings opens the settings domain and installs its resolver.
func (d *Domains) openSettings(ctx context.Context, o Options) error {
	if err := kset.CheckDeployment(o.Config.Settings.Settings); err != nil {
		return err
	}
	sd, err := settings.Open(ctx, o.URL)
	if err != nil {
		return err
	}
	d.dbs = append(d.dbs, sd)
	ttl := o.SettingsTTL
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	d.Settings = settings.NewService(&settings.Store{DB: sd}, o.Config.Settings.Settings, ttl)
	d.Settings.Prompt = d.promptOf
	kset.Install(d.Settings.Resolver)
	return nil
}

// openLLM builds the LLM Gateway over its ledger, takes the operator's prompts, and lets the settings ask whether a
// model is set up.
func (d *Domains) openLLM(ctx context.Context, o Options) error {
	own, err := prompts.UseFolder(o.Config.Prompts)
	if err != nil {
		return err
	}
	if len(own) > 0 {
		slog.InfoContext(ctx, "prompts of your own are used", "folder", o.Config.Prompts, "prompts", own)
	}
	d.LLM = o.LLM
	if d.LLM == nil {
		x, err := d.open(ctx, o.URL, llmgateway.Schema)
		if err != nil {
			return err
		}
		d.LLM, err = llmgateway.Build(ctx, llmgateway.Options{DB: x, Models: o.Config.Models, Own: o.Models})
		if err != nil {
			return err
		}
	}
	d.Gen = d.LLM.Gateway
	kset.InstallLLM(d.LLM.Gateway.Serves)
	return nil
}

// openIndexOf opens the search schema and, when the operator named a search engine and the host brings no index of its
// own, the index there. It sets the index for the steps after it.
func (d *Domains) openIndexOf(all *Options) func(context.Context, Options) error {
	return func(ctx context.Context, o Options) error {
		var err error
		if d.searchDB, err = d.migrated(ctx, o.URL, search.DBSchema, search.Migrations()); err != nil {
			return err
		}
		if o.Index != nil || !o.Config.SearchOutside() {
			return nil
		}
		name, err := search.NameOf(ctx, d.searchDB)
		if err != nil {
			return err
		}
		ix, err := opensearch.Open(o.Config.SearchURL, opensearch.Options{Prefix: name})
		if err != nil {
			return err
		}
		if err := ix.Ready(ctx); err != nil {
			return fmt.Errorf("OpenSearch does not answer. Start it with docker compose up -d opensearch, or set "+
				"search_url to where it is, or to memory:// to search in this process: %w", err)
		}
		all.Index = ix
		return nil
	}
}

// openRegistry opens the registry, ingest, knowledge and review domains and wires them to each other.
func (d *Domains) openRegistry(ctx context.Context, o Options) error {
	rd, err := d.migrated(ctx, o.URL, registry.Schema, registry.Migrations())
	if err != nil {
		return err
	}
	if d.RegStore, err = store.Open(ctx, rd, scope.Default, registry.Tables()...); err != nil {
		return err
	}
	if err := d.openIngest(ctx, o); err != nil {
		return err
	}
	return d.openKnowledge(ctx, o)
}

// openIngest opens the document layer, and picks the store that the knowledge layer reads. The shared index holds the
// passages of that store.
func (d *Domains) openIngest(ctx context.Context, o Options) error {
	idb, err := d.migrated(ctx, o.URL, "ingest", ingest.Migrations())
	if err != nil {
		return err
	}
	parse.Allow(o.Config.ReadMemoryMB)
	bs := o.Blobs
	if bs == nil {
		if bs, err = blob.NewFile(cmp.Or(o.Config.Files, filepath.Join(os.TempDir(), "argus-blobs"))); err != nil {
			return err
		}
	}
	d.blobs = bs
	own := o.Index
	if o.Documents != nil {
		own = nil
	}
	d.Ingest, err = ingest.Open(ctx, idb, scope.Default, ingest.Options{Blobs: bs, Jobs: d.Jobs,
		Changed: d.DocumentsChanged, Index: own, Embedder: d.embedder, Folders: o.Config.SyncFolders,
		PrivateHosts: o.Config.Automations.PrivateHosts})
	if err != nil {
		return err
	}
	d.Docs = docs.Reader{Store: d.Ingest.Library()}
	if o.Documents != nil {
		d.Docs.Store = docsearch.Over(o.Documents, docsearch.Options{Index: o.Index, DB: idb, Embedder: d.embedder})
	}
	return nil
}

// embedder makes the vectors of passages the way the namespace's settings ask for: a hash of words, or a model.
func (d *Domains) embedder(ctx context.Context) (index.Embedder, error) {
	return search.MakeEmbedder(ctx, kset.Effective(ctx).GetSearch().GetEmbedder(), d.LLM.Gateway, nil)
}

// openKnowledge opens knowledge and review, each the other's port.
func (d *Domains) openKnowledge(ctx context.Context, o Options) error {
	kdb, err := d.migrated(ctx, o.URL, "knowledge", knowledge.Migrations())
	if err != nil {
		return err
	}
	rvdb, err := d.migrated(ctx, o.URL, review.DBSchema, review.Migrations())
	if err != nil {
		return err
	}
	if d.Review, err = review.Open(ctx, rvdb, scope.Default, review.Options{}); err != nil {
		return err
	}
	d.Knowledge, err = knowledge.Open(ctx, kdb, scope.Default, knowledge.Options{
		Registry: ontoview.Source{Reg: registry.NewStore(d.RegStore)}, Review: d.Review,
		Docs: d.Docs, LLM: d.Gen, Matched: func(_ context.Context, s scope.Scope) { d.followers.follow(s) },
		Changed: func(_ context.Context, s scope.Scope) { d.checkers.follow(s) }})
	if err != nil {
		return err
	}
	d.Review.SetPorts(review.KnowledgeGraph{K: d.Knowledge}, review.RegistrySchema{St: d.RegStore})
	d.Review.SetSources(sourceText{d: d})
	d.Review.SetTogether(d.Together)
	return nil
}

// openExtraction opens the extraction domain over the others.
func (d *Domains) openExtraction(ctx context.Context, o Options) error {
	edb, err := d.migrated(ctx, o.URL, "extraction", extraction.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, edb, scope.Default, extraction.Tables...)
	if err != nil {
		return err
	}
	d.Extraction = &extraction.Service{St: st, Reg: registry.NewStore(d.RegStore), K: d.Knowledge, Read: d.Docs,
		Gen: d.Gen, Meaning: d.meaningFor}
	return nil
}

// openSearch opens the search domain and its follower over the knowledge graph.
func (d *Domains) openSearch(ctx context.Context, o Options) error {
	order := o.Reranker
	if r := o.Config.Rerank; order == nil && r.URL != "" {
		order = core.NewHTTP(r.URL, r.Model, r.Key)
	}
	d.Search = search.New(search.Options{Knowledge: d.Knowledge, Registry: searchRegistry{St: d.RegStore},
		Docs: d.Docs, DB: d.searchDB, Embed: d.LLM.Gateway, Gen: d.Gen, Reranker: order,
		Index: o.Index, Graph: graphpg.New})
	return nil
}

// openAlerts opens alerts and alignment, and plugs alignment and the review tags into the registry's exports.
func (d *Domains) openAlerts(ctx context.Context, o Options) error {
	adb, err := d.migrated(ctx, o.URL, alerts.Schema, alerts.Migrations())
	if err != nil {
		return err
	}
	if d.Alerts, err = alerts.Open(ctx, adb, scope.Default, alerts.Options{Knowledge: d.Knowledge,
		Team: reviewTeam{R: d.Review}}); err != nil {
		return err
	}
	ldb, err := d.migrated(ctx, o.URL, align.Schema, align.Migrations())
	if err != nil {
		return err
	}
	lst, err := store.Open(ctx, ldb, scope.Default, align.Tables()...)
	if err != nil {
		return err
	}
	align.UseFolder(o.Config.Vocabularies)
	tags := review.RegistryExtras{Review: d.Review}
	d.Aligner = &align.Aligner{St: lst, Onto: align.RegistryOntologies{St: d.RegStore}, Tags: tags}
	extras := review.RegistryExtras{Review: d.Review, Extras: &align.Extras{Al: d.Aligner,
		Next: &instances{d: d}}}
	d.Registry = &registry.Service{St: d.RegStore, ABox: &abox{d: d}, Extras: extras, Edits: schemaEdits{d: d}}
	return nil
}

// openReasoner opens the reasoner, which asks the registry and the knowledge domain through their services.
func (d *Domains) openReasoner(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, reasoner.Schema, reasoner.Migrations())
	if err != nil {
		return err
	}
	d.Reasoner = &reasoner.Service{Store: &reasoner.Store{DB: x}, Registry: d.Registry,
		Knowledge: &knowledge.Handler{K: d.Knowledge}}
	return nil
}
