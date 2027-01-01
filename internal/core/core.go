// Package core is every domain in one process: it opens them over one database, wires their ports to each other, and
// holds what needs more than one of them, such as the jobs, the agent tools, the graph as RDF and the clones of a
// namespace. It knows no HTTP routes. internal/rest and package server put it on the network.
package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/access/v1/accessv1connect"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	clusterspb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	livedocspb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search/graphpg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/outbound"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	peoplestore "github.com/gstamatakis95/argus-knowledge-base/internal/people/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/blob"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	_ "github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
	"github.com/gstamatakis95/argus-knowledge-base/ports/rerank"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search/postgres"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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
	Settings   *namespaces.Settings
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
	Tests      *answertests.Service
	Rules      *rules.Rules
	Access     *people.Service
	LiveDocs   *livedocs.Service
	Clusters   *clusters.Service
	Records    *records.Service
	Taxonomies *taxonomies.Service
	followers  *followers // take what a save started
	checkers   *followers // have live documents, pinned clusters, records and taxonomies checked after a save
	LLM        *llmgateway.Domain
	Gen        port.Generator
	Views      tool.Set // the agent tools that answer with what the workbench shows, none when nil

	accessStore peoplestore.Store
	searchDB    db.DB
	index       *postgres.Index // nil when search is in memory or the host's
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
	if d.index != nil {
		d.index.Close()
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
	sd, err := namespaces.OpenSettings(ctx, o.URL)
	if err != nil {
		return err
	}
	d.dbs = append(d.dbs, sd)
	ttl := o.SettingsTTL
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	d.Settings = namespaces.NewSettings(&namespaces.SettingsStore{DB: sd}, o.Config.Settings.Settings, ttl)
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
		ready, err := providers.Configured(ctx, o.Config.Models)
		if err != nil {
			return err
		}
		d.LLM, err = llmgateway.Build(ctx, llmgateway.Options{DB: x, Models: o.Config.Models,
			Providers: append(ready, o.Models...), Open: typedIn(o.Config.Automations.PrivateHosts)})
		if err != nil {
			return err
		}
	}
	d.Gen = d.LLM.Gateway
	kset.InstallLLM(d.LLM.Gateway)
	return nil
}

// typedIn makes the providers that people register while Argus runs. Unless private is set, none leads into the network
// that Argus runs in.
func typedIn(private bool) llmgateway.OpenFunc {
	client := outbound.Client("model-provider", port.Timeout, private)
	return func(ctx context.Context, info *gatewayv1.ProviderInfo, key func(context.Context) (string, error)) (
		port.Provider, error) {
		if info.GetUrl() != "" {
			if err := outbound.CheckURL(info.GetUrl(), private); err != nil {
				return nil, err
			}
		}
		return providers.Open(ctx, providers.Config{ProviderInfo: info, Key: key, Client: client})
	}
}

// openIndexOf opens the search schema and, unless the host brings an index of its own or search is in memory, the index
// in Postgres. It sets the index for the steps after it.
func (d *Domains) openIndexOf(all *Options) func(context.Context, Options) error {
	return func(ctx context.Context, o Options) error {
		var err error
		if d.searchDB, err = d.migrated(ctx, o.URL, search.DBSchema, search.Migrations()); err != nil {
			return err
		}
		url, name := o.Config.SearchIn(o.URL), ""
		if o.Index != nil || url == "" {
			return nil
		}
		if url != o.URL {
			if name, err = search.NameOf(ctx, d.searchDB); err != nil {
				return err
			}
		}
		ix, err := postgres.Open(ctx, url, name)
		if err != nil {
			return fmt.Errorf("cannot open the search index, search_url says where it is: %w", err)
		}
		d.index, all.Index = ix, ix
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
	ingest.Allow(o.Config.ReadMemoryMB)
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
		d.Docs.Store = docs.Over(o.Documents, docs.FinderOptions{Index: o.Index, DB: idb, Embedder: d.embedder})
	}
	return nil
}

// embedder makes the vectors of passages the way the namespace's settings ask for: a hash of words, or a model.
func (d *Domains) embedder(ctx context.Context) (docs.Embedder, error) {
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
		Registry: knowledge.OntologySource{Reg: registry.NewStore(d.RegStore)}, Review: d.Review,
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
		Gen: d.Gen, Meaning: d.meaningFor, Unstored: ingest.Unstored}
	return nil
}

// openSearch opens the search domain and its follower over the knowledge graph.
func (d *Domains) openSearch(ctx context.Context, o Options) error {
	order := o.Reranker
	if r := o.Config.Rerank; order == nil && r.URL != "" {
		order = search.NewHTTPOrder(r.URL, r.Model, r.Key)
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
	d.Registry = &registry.Service{St: d.RegStore, ABox: &abox{d: d}, Extras: &exports{d: d}, Edits: schemaEdits{d: d}}
	return nil
}

// openReasoner opens the reasoner, which asks the registry through its service and the knowledge
// domain through its port.
func (d *Domains) openReasoner(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, reasoner.Schema, reasoner.Migrations())
	if err != nil {
		return err
	}
	d.Reasoner = &reasoner.Service{Store: &reasoner.Store{DB: x}, Registry: d.Registry,
		Knowledge: graph{d}}
	return nil
}

// The access domain in this process: the namespaces it names, and the job that erases a tenant.

// EraseKind is the kind of the jobs that erase a tenant.
const EraseKind = "tenant.erase"

// eraseAttempts is how often erasing a tenant is tried. It waits for the work that still runs there.
const eraseAttempts = 12

// openAccess opens the access domain over the list of namespaces.
func (d *Domains) openAccess(ctx context.Context, o Options) error {
	st, err := peoplestore.Open(ctx, o.URL)
	if err != nil {
		return err
	}
	d.accessStore = st
	d.Access = &people.Service{DB: st, Namespaces: namespaceList{d.Namespaces}, Engine: access.Grants{},
		Erase: d.eraseLater}
	d.Review.SetTeam(members{d})
	return nil
}

// namespaceList is the list of namespaces as the access domain names them.
type namespaceList struct{ s *namespaces.Service }

// named is a namespace in the words of the access domain.
func named(n namespaces.Namespace) peoplestore.Namespace {
	out := peoplestore.Namespace{Name: n.Name, Description: n.Title}
	out.CreatedAt, _ = time.Parse(time.RFC3339Nano, n.CreatedAt)
	return out
}

// List lists the namespaces of a tenant that somebody can have a role on.
func (l namespaceList) List(ctx context.Context, tenant string) ([]peoplestore.Namespace, error) {
	ns, err := l.s.List(ctx, tenant)
	ns = slices.DeleteFunc(ns, func(n namespaces.Namespace) bool { return n.State == namespaces.Deleting })
	out := make([]peoplestore.Namespace, len(ns))
	for i, n := range ns {
		out[i] = named(n)
	}
	return out, err
}

// Create adds an empty namespace.
func (l namespaceList) Create(ctx context.Context, tenant, name, title, by string) (peoplestore.Namespace, error) {
	n, err := l.s.Create(ctx, tenant, name, title, by)
	return named(n), err
}

// eraseLater files the job that erases a tenant.
func (d *Domains) eraseLater(ctx context.Context, tenant string) error {
	_, err := d.Jobs.Enqueue(ctx, scope.Scope{Tenant: tenant, Namespace: scope.DefaultNamespace},
		jobs.Job{Kind: EraseKind, MaxAttempts: eraseAttempts})
	return err
}

// eraseTenant is the handler of tenant.erase jobs: the queued work of a tenant, everything in its namespaces, the files
// that wait to be read, and last its people and rights. It can start over at any point. What was spent on models stays,
// since the bill for it does.
func (d *Domains) eraseTenant(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	tenant := j.Scope.Tenant
	if tenant == scope.DefaultTenant {
		return nil, jobs.Fatal(errors.New("the default tenant is never erased"))
	}
	if leaving, err := d.Access.Leaving(ctx, tenant); err != nil || !leaving {
		return nil, err
	}
	running, err := d.Jobs.Drop(ctx, tenant, j.ID)
	if err != nil {
		return nil, err
	}
	if running > 0 {
		return nil, fmt.Errorf("%d jobs of %s still run", running, tenant)
	}
	if err := d.Namespaces.EraseAll(ctx, tenant); err != nil {
		return nil, err
	}
	if err := d.Tests.EraseTenant(ctx, tenant); err != nil {
		return nil, err
	}
	if err := d.Settings.Store.EraseTenant(ctx, tenant); err != nil {
		return nil, err
	}
	if err := d.eraseFiles(ctx, tenant+"/"); err != nil {
		return nil, err
	}
	if err := d.LLM.EraseTenant(ctx, tenant); err != nil {
		return nil, err
	}
	return nil, d.Access.Forget(ctx, tenant)
}

// eraseFiles deletes the files that somebody dropped and that were not read yet, all those under a prefix.
func (d *Domains) eraseFiles(ctx context.Context, prefix string) error {
	files, err := d.blobs.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := d.blobs.Delete(ctx, f.Key); err != nil && !errors.Is(err, blob.ErrNotFound) {
			return err
		}
	}
	return nil
}

// The changes agents make over MCP. Each can be tried first: it runs, what it would change is shown, and it is taken
// back at once. Each is kept with the versions it replaced, so that the agent or a person can undo it later. What a
// person changes in the workbench is kept the same way, for the Undo it offers.

const (
	// maxShown is the most things of a change that are listed one by one.
	maxShown = 20
	// changeSets is the kind of the ontology's change sets, which know how to undo themselves.
	changeSets = "change_sets"
	// ByPerson is the operation of a change that a person made in the workbench, kept so that they can undo it.
	ByPerson = "workbench"
)

// ErrNoChange is a change that is not on record.
var ErrNoChange = errors.New("there is no such change, list_agent_changes lists them")

// Touched is one thing of a change, for an agent or a person to read.
type Touched struct {
	What   string         `json:"what"`
	ID     string         `json:"id"`
	Label  string         `json:"label"`
	How    string         `json:"how"`
	Fields map[string]any `json:"fields,omitempty"`
}

// Summary is what a change touches: the things people know, one by one, and how many there are of each kind. DecidedBy
// is the person who told the agent to make it, when one did.
type Summary struct {
	Counts    map[string]int `json:"counts"`
	Things    []Touched      `json:"things"`
	More      int            `json:"more,omitempty"`
	DecidedBy string         `json:"decided_by,omitempty"`
}

// shownKinds are the kinds of thing a summary lists, under the names people know them by. The rest are bookkeeping.
var shownKinds = map[string]string{"assertions": "fact", "entities": "entity", "class": "class",
	"property": "property", "review_tags": "review status", "review_items": "review item", "rules": "guidance",
	"fact_suggestions": "suggestion", "team_comments": "comment", "team_assignments": "assignment",
	"team_owners": "owner", "team_proposals": "proposal", "team_views": "view",
	"entity_summaries": "summary"}

// passing are the kinds that tell people what happened. They stay when a change is undone.
var passing = []string{review.Notifications.Name, review.Events.Name}

// changeable are the stores that a change can be tried in and taken back from, bound to a scope.
func (d *Domains) changeable(ctx context.Context, sc scope.Scope) ([]*store.Store, error) {
	all := []*store.Store{d.RegStore, d.Knowledge.Store(), d.Review.Store(), d.Extraction.St,
		d.Alerts.Store()}
	for i, st := range all {
		b, err := st.For(ctx, sc)
		if err != nil {
			return nil, err
		}
		all[i] = b
	}
	return all, nil
}

// within runs fn in one transaction of each store, opened by open.
func within(ctx context.Context, sts []*store.Store, open func(*store.Store, context.Context,
	func(context.Context) error) error, fn func(context.Context) error) error {
	if len(sts) == 0 {
		return fn(ctx)
	}
	return open(sts[0], ctx, func(ctx context.Context) error { return within(ctx, sts[1:], open, fn) })
}

// Together runs a change that writes to several stores. All of it is kept, or nothing when it fails.
func (d *Domains) Together(ctx context.Context, fn func(ctx context.Context) error) error {
	sts, err := d.changeable(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	return within(ctx, sts, (*store.Store).InTx, fn)
}

// TryChange runs a change, says what it would touch and takes it back.
func (d *Domains) TryChange(ctx context.Context, sc scope.Scope, run func(ctx context.Context)) (*Summary, error) {
	sts, err := d.movable(ctx, sc)
	if err != nil {
		return nil, err
	}
	ctx, rec := store.Keeping(ctx)
	if err := within(ctx, sts, (*store.Store).Try, func(ctx context.Context) error {
		run(ctx)
		return nil
	}); err != nil {
		return nil, err
	}
	return d.summary(scope.With(ctx, sc), rec.Changes())
}

// KeepChange runs a change and keeps what it touched. The id is empty when it touched nothing.
func (d *Domains) KeepChange(ctx context.Context, sc scope.Scope, operation, actor string,
	run func(ctx context.Context)) (string, error) {
	kept, rec := store.Keeping(ctx)
	run(kept)
	things := slices.DeleteFunc(rec.Changes(), func(k store.Kept) bool { return slices.Contains(passing, k.Kind) })
	if len(things) == 0 {
		return "", nil
	}
	ctx = scope.With(ctx, sc)
	sum, err := d.summary(ctx, things)
	if err != nil {
		return "", err
	}
	if access.Decided(ctx) {
		sum.DecidedBy = actor
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return "", err
	}
	return r.Store().Insert(ctx, review.AgentChanges, store.Row{"operation": operation, "actor": actor,
		"things": store.Normalize(things), "summary": store.Normalize(sum)})
}

// summary says what a change touched.
func (d *Domains) summary(ctx context.Context, ks []store.Kept) (*Summary, error) {
	out := &Summary{Counts: map[string]int{}, Things: []Touched{}}
	a, err := d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	label, err := a.Labeller(ctx, newEntities(ks))
	if err != nil {
		return nil, err
	}
	for _, k := range ks {
		what := shownKinds[k.Kind]
		if what == "" {
			continue
		}
		out.Counts[what]++
		if len(out.Things) == maxShown {
			out.More++
			continue
		}
		data := k.New
		t := Touched{What: what, ID: k.ID, How: "changed", Fields: store.FieldsChanged(k)}
		switch {
		case len(k.Was) == 0:
			t.How, t.Fields = "added", nil
		case k.Gone:
			t.How, t.Fields, data = "removed", nil, k.Old
		}
		t.Label = label(k.Kind, data)
		out.Things = append(out.Things, t)
	}
	return out, nil
}

// newEntities are the entities a change wrote. One that was only tried is nowhere else.
func newEntities(ks []store.Kept) []store.Row {
	var out []store.Row
	for _, k := range ks {
		if k.Kind == "entities" && k.New != nil {
			out = append(out, k.New)
		}
	}
	return out
}

// AgentChange is a change on record.
type AgentChange struct {
	ID        string   `json:"id"`
	Operation string   `json:"operation"`
	By        string   `json:"by"`
	Who       string   `json:"who,omitempty"`
	At        string   `json:"at"`
	UndoneBy  string   `json:"undone_by,omitempty"`
	UndoneAt  string   `json:"undone_at,omitempty"`
	Summary   any      `json:"summary"`
	Kinds     []string `json:"-"`
	things    []any
}

// changeOf reads a change from its row.
func changeOf(r store.Row) *AgentChange {
	c := &AgentChange{ID: store.Str(r, "id"), Operation: store.Str(r, "operation"), By: store.Str(r, "actor"),
		At: store.Str(r, "created_at"), UndoneBy: store.Str(r, "undone_by"), UndoneAt: store.Str(r, "undone_at"),
		Summary: r["summary"], things: store.List(r, "things")}
	for _, k := range c.kept() {
		if !slices.Contains(c.Kinds, k.Kind) {
			c.Kinds = append(c.Kinds, k.Kind)
		}
	}
	return c
}

// kept are the things of a change, as the store restores them.
func (c *AgentChange) kept() []store.Kept {
	out := make([]store.Kept, 0, len(c.things))
	for _, x := range c.things {
		m, _ := x.(map[string]any)
		out = append(out, store.Kept{Schema: store.Str(m, "schema"), Kind: store.Str(m, "kind"),
			ID: store.Str(m, "id"), Was: store.Strings(m, "was"), Own: store.Strings(m, "own"),
			Gone: store.Bool(m, "gone")})
	}
	return out
}

// AgentChanges lists the changes agents made, newest first, those of one agent when by names it.
func (d *Domains) AgentChanges(ctx context.Context, by string, limit int) ([]*AgentChange, error) {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.Ne("operation", ByPerson)
	if by != "" {
		where = expr.And(where, expr.Eq("actor", by))
	}
	rows, err := r.Store().Rows(ctx, review.AgentChanges, store.Query{Where: where,
		Order: []expr.Order{expr.Desc("created_at"), expr.Desc("id")}, Limit: limit})
	if err != nil {
		return nil, err
	}
	agents, err := r.Agents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*AgentChange, len(rows))
	for i, row := range rows {
		out[i] = changeOf(row)
		out[i].Who = cmp.Or(agents[out[i].By], "an agent")
	}
	return out, nil
}

// AgentChange reads one change, ErrNoChange when there is none.
func (d *Domains) AgentChange(ctx context.Context, id string) (*AgentChange, error) {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	row, err := r.Store().Get(ctx, review.AgentChanges, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, ErrNoChange
	}
	return changeOf(row), nil
}

// Undo takes a change back, all of it or nothing. It returns a store.MovedOn when somebody changed one of the things
// since or built on one that would go, unless force is set.
func (d *Domains) Undo(ctx context.Context, c *AgentChange, by string, force bool) error {
	if c.UndoneBy != "" {
		return fmt.Errorf("%s was undone already, by %s", c.ID, c.UndoneBy)
	}
	sts, err := d.changeable(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	if err := within(ctx, sts, (*store.Store).InTx, func(ctx context.Context) error {
		gone, err := d.undoOntology(ctx, c, by, force)
		if err != nil {
			return err
		}
		if err := restore(ctx, sts, c, by, force); err != nil {
			return err
		}
		if err := d.Unused(ctx, append(gone, c.addedEntities()...), force); err != nil {
			return err
		}
		if err := d.logUndo(ctx, c.ID, by); err != nil {
			return err
		}
		r, err := d.ReviewIn(ctx)
		if err != nil {
			return err
		}
		n, err := r.Store().Update(ctx, review.AgentChanges, expr.And(expr.Eq("id", c.ID), expr.IsNull("undone_at")),
			"", store.Row{"undone_by": cmp.Or(by, "somebody"), "undone_at": store.Now()})
		if err == nil && n == 0 {
			err = fmt.Errorf("%s was undone meanwhile", c.ID)
		}
		return err
	}); err != nil {
		return err
	}
	return d.dropAdded(ctx, c, by)
}

// addedEntities are the ids of the entities that a change added.
func (c *AgentChange) addedEntities() []string {
	var out []string
	for _, k := range c.kept() {
		if len(k.Was) == 0 && k.Kind == knowledge.Entities.Name {
			out = append(out, k.ID)
		}
	}
	return out
}

// Unused returns a store.MovedOn when a live fact or entity still needs one of the entities, classes or properties that
// were just taken away, unless force is set. It is called in the transaction that took them away, after everything else
// went back, so what it finds was built on them since.
func (d *Domains) Unused(ctx context.Context, gone []string, force bool) error {
	if len(gone) == 0 || force {
		return nil
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	for _, id := range gone {
		by, err := k.Uses(ctx, id)
		if err != nil {
			return err
		}
		if by != "" {
			return &store.MovedOn{ID: id, UsedBy: by}
		}
	}
	return nil
}

// restore puts back what a change replaced, the last thing it touched first.
func restore(ctx context.Context, sts []*store.Store, c *AgentChange, by string, force bool) error {
	at := map[string]*store.Store{}
	for _, st := range sts {
		at[st.DB().Schema()] = st
	}
	ks := slices.DeleteFunc(c.kept(), func(k store.Kept) bool {
		st := at[k.Schema]
		return st == nil || st.Table(k.Kind) == nil || k.Schema == registry.Schema && !ownSets(k)
	})
	slices.Reverse(ks)
	for len(ks) > 0 {
		n := 1
		for n < len(ks) && ks[n].Schema == ks[0].Schema && ks[n].Kind == ks[0].Kind {
			n++
		}
		st := at[ks[0].Schema]
		err := st.Restore(st.Acting(ctx, "human", by, "undo "+c.ID, true), ks[:n],
			force || ks[0].Schema == registry.Schema)
		if later, ok := errors.AsType[*store.MovedOn](err); ok {
			later.Kind = cmp.Or(shownKinds[later.Kind], later.Kind)
		}
		if err != nil {
			return err
		}
		ks = ks[n:]
	}
	return nil
}

// logUndo notes an undo in the log of the graph, for those who follow it.
func (d *Domains) logUndo(ctx context.Context, id, by string) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	_, err = k.Store().Insert(ctx, knowledge.Oplog, store.Row{"op": map[string]any{"op": "undo_change",
		"change": id}, "author_kind": access.Hand(ctx), "author": by, "version": "", "created_at": store.NowOf(ctx)})
	return err
}

// ownSets tells whether a thing of the registry is an older change set that a change marked, such as a draft that was
// applied. The rest follows from reverting.
func ownSets(k store.Kept) bool {
	return len(k.Was) > 0 && (k.Kind == changeSets || k.Kind == registry.ChangeOps.Name)
}

// undoOntology reverts the change sets a change made, newest first, and returns the classes and properties that
// are gone with them.
func (d *Domains) undoOntology(ctx context.Context, c *AgentChange, by string, force bool) ([]string, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, k := range slices.Backward(c.kept()) {
		if k.Schema != registry.Schema || k.Kind != changeSets || len(k.Was) > 0 {
			continue
		}
		ops, err := reg.OpsOf(ctx, k.ID)
		if err != nil {
			return nil, err
		}
		if len(ops) == 0 {
			continue
		}
		res, err := reg.RevertBy(ctx, k.ID, by, force)
		if errors.Is(err, fault.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(res.Conflicts) > 0 {
			return nil, &store.MovedOn{Kind: "ontology change", ID: k.ID,
				By: "a later change to the same classes or properties"}
		}
		gone = append(gone, res.Removed()...)
	}
	return gone, nil
}

// The answer tests over the other domains: questions are asked the way the Ask screen asks them, queries run over the
// same graph as RunSparql, and answers are graded through the LLM Gateway.

// openAnswerTests opens the answer tests over Ask, the graph and the LLM Gateway.
func (d *Domains) openAnswerTests(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, answertests.Schema, answertests.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, answertests.Tables...)
	if err != nil {
		return err
	}
	d.Tests = &answertests.Service{Home: st, Jobs: d.Jobs, Answerer: testAnswerer{d}, Querier: testQuerier{d},
		Searcher: testSearcher{d},
		Grader: answertests.ModelGrader{Gen: d.Gen, Ready: func(ctx context.Context) bool {
			return kset.LLMOn(ctx, answertests.Step)
		}}}
	d.Extraction.Gone, d.Extraction.Returned = d.sourcesGone, d.sourcesReturned
	return nil
}

// sourcesGone has the answers of tests, the live documents, the pinned clusters, the records and, after a purge, the
// proposals of discovery let go of the words of deleted sources.
func (d *Domains) sourcesGone(ctx context.Context, ids []string, purged bool) error {
	if purged {
		reg, err := d.RegistryIn(ctx)
		if err != nil {
			return err
		}
		if err := reg.PurgeQuotes(ctx, ids); err != nil {
			return err
		}
	}
	return errors.Join(d.Tests.Erase(ctx, scope.Of(ctx), ids), d.LiveDocs.Gone(ctx, scope.Of(ctx), ids, purged),
		d.Clusters.Gone(ctx, scope.Of(ctx), ids), d.Records.Gone(ctx, scope.Of(ctx), ids),
		d.Taxonomies.Gone(ctx, scope.Of(ctx), ids, purged))
}

// sourcesReturned tells them that deleted sources are there again.
func (d *Domains) sourcesReturned(ctx context.Context, ids []string) error {
	return errors.Join(d.Tests.Returned(ctx, scope.Of(ctx), ids), d.LiveDocs.Returned(ctx, scope.Of(ctx), ids))
}

// testAnswerer asks through the domain of the Ask screen.
type testAnswerer struct{ d *Domains }

// Answer asks a question at its point in time.
func (t testAnswerer) Answer(ctx context.Context, q answertests.Asked) (*answertests.Reply, error) {
	a, err := t.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	today, err := ask.DayOf(q.Options.GetToday())
	if err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	req := ask.Request{Options: optionsOf(q.Options), Today: today,
		Question: q.Text, World: q.AsOf, KnownAt: q.KnownAt, Mode: "rules", Models: q.Models,
		RunID: q.Run, BudgetUSD: q.Budget}
	if q.UseModel {
		req.Mode = "model"
	}
	out, err := a.Ask(store.Live(ctx), req)
	if err != nil {
		return nil, err
	}
	return replyOf(out), nil
}

// Check refuses a namespace that nobody made or filled, and options that no question can be asked with.
func (t testAnswerer) Check(ctx context.Context, target scope.Scope, o *pb.AskOptions) error {
	if used, err := t.d.used(scope.With(ctx, target), target); err != nil {
		return err
	} else if !used {
		return fault.NotFound("there is no namespace %q", target.Namespace)
	}
	if o.GetLimits().GetBudgetUsd() != 0 {
		return fault.Invalid("a run has one budget for all its questions, budget_usd beside the options")
	}
	_, err := ask.DayOf(o.GetToday())
	if err := errors.Join(err, optionsOf(o).Check()); err != nil {
		return fault.As(fault.ErrInvalid, err)
	}
	return nil
}

// optionsOf reads the options of a run as Ask reads those of a question.
func optionsOf(o *pb.AskOptions) ask.Options {
	out := ask.OptionsOf(o.GetInclude(), o.GetLimits(), o.GetRanking())
	out.Reflect = o.GetMode() == askv1.AnswerMode_ANSWER_MODE_REFLECT
	return out
}

// replyOf is the part of an answer a test keeps, with every document its citations rest on.
func replyOf(a *ask.Answer) *answertests.Reply {
	r := &answertests.Reply{Answer: &pb.Answer{Text: a.Answer, Status: a.Status, Writer: a.Writer,
		WriterNote: a.WriterNote}, SpendUSD: a.CostUSD}
	for _, c := range a.Citations {
		x := &pb.Citation{Kind: c.Kind, Id: c.ID, Text: c.Text}
		if f := c.CitedFact; f != nil {
			x.Property, x.PropertyId, x.Value = f.Property.Label, f.Property.ID, f.Value
			x.Denied = f.Stance != "" && f.Stance != "asserted"
			if f.Subject != nil {
				x.Subject = f.Subject.Name
			}
		}
		if len(c.Evidence) > 0 {
			x.Quote = c.Evidence[0].Quote
		}
		for _, q := range c.Evidence {
			if q.DocID != "" && !slices.Contains(r.Docs, q.DocID) {
				r.Docs = append(r.Docs, q.DocID)
			}
		}
		r.Answer.Citations = append(r.Answer.Citations, x)
	}
	return r
}

// testSearcher searches as Ask does, with the settings of a preset.
type testSearcher struct{ d *Domains }

// With puts a preset in the place of the settings, for what the context carries.
func (t testSearcher) With(ctx context.Context, preset string) (context.Context, *pb.PresetTried, error) {
	ctx, err := t.d.Settings.WithPreset(ctx, preset)
	if err != nil {
		return ctx, nil, err
	}
	b, err := t.d.Search.For(ctx)
	if err != nil {
		return ctx, nil, err
	}
	ranking, err := b.RankingOf(ctx, nil, true)
	if err != nil {
		return ctx, nil, err
	}
	facts, passages := ask.Gives(ctx)
	return ctx, &pb.PresetTried{Ranking: ranking, Facts: int32(facts), Passages: int32(passages)}, nil
}

// Find runs one search of a question.
func (t testSearcher) Find(ctx context.Context, text, asOf, kind string) ([]*answertests.Found, error) {
	b, err := t.d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{"fact": "facts", "passage": "chunks"}
	got, err := b.Search(store.Live(ctx), search.Request{Q: text, Kinds: []string{kinds[kind]}, Limit: 200,
		ForAsk: true, When: search.When{ValidAt: asOf}})
	if err != nil {
		return nil, err
	}
	rows := got["results"].([]map[string]any)
	out := make([]*answertests.Found, len(rows))
	for i, x := range rows {
		out[i] = &answertests.Found{Kind: kind, Id: basic.String(x["id"]), Text: basic.String(x["text"]),
			Subject: basic.String(x["subject"]), Property: basic.String(x["property"]),
			PropertyId: basic.String(x["property_id"]), Value: basic.String(x["object"])}
	}
	return out, nil
}

// testQuerier runs queries over the graph at a point in time.
type testQuerier struct{ d *Domains }

// Rows runs a query and returns its distinct rows as text, sorted.
func (t testQuerier) Rows(ctx context.Context, query, asOf, knownAt string) ([]string, error) {
	at, err := bitemporal.PointOf(asOf, knownAt)
	if err != nil {
		return nil, fault.As(fault.ErrInvalid, err)
	}
	a, err := t.d.SPARQL(store.WithView(ctx, at), query, false)
	if errors.Is(err, fault.ErrInvalid) {
		return nil, fault.Invalid("%s", rdf.QueryMessage(err, 300))
	}
	if err != nil {
		return nil, err
	}
	return answers(a), nil
}

// answers writes the distinct rows of an answer as text, sorted: the values joined by " | ", None for a missing one.
func answers(a *rdf.Answer) []string {
	if a.Ask {
		return []string{map[bool]string{true: "true", false: "false"}[a.Yes]}
	}
	out := make([]string, 0, len(a.Rows))
	for _, row := range a.Rows {
		cells := make([]string, len(row))
		for i, v := range row {
			cells[i] = "None"
			if v != nil {
				cells[i] = *v
			}
		}
		out = append(out, strings.Join(cells, " | "))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// The registry's ABox port over the knowledge domain: domain, range, datatype, enum, cardinality, disjointness,
// identity, provenance and rejected facts.

// abox implements registry.ABox over the knowledge domain.
type abox struct {
	d *Domains
}

var _ registry.ABox = (*abox)(nil)

// aboxData is what the checks read.
type aboxData struct {
	ents  map[string]store.Row
	order []string
	facts []store.Row
	evs   map[string][]store.Row
	docs  map[string]documents.Document
	items map[string][]knowledge.Item
}

// load reads the active entities, committed facts, their evidence, the documents and the review items.
func (a *abox) load(ctx context.Context) (*aboxData, error) {
	k, err := a.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	out := &aboxData{ents: map[string]store.Row{}, evs: map[string][]store.Row{}, docs: map[string]documents.Document{},
		items: map[string][]knowledge.Item{}}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		out.ents[store.Str(e, "id")] = e
		out.order = append(out.order, store.Str(e, "id"))
	}
	if out.facts, err = k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("status",
		"committed")}); err != nil {
		return nil, err
	}
	if err := a.loadRest(ctx, k, out); err != nil {
		return nil, err
	}
	return out, nil
}

// loadRest reads the evidence, the documents and the review items.
func (a *abox) loadRest(ctx context.Context, k *knowledge.Knowledge, out *aboxData) error {
	evs, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion")})
	if err != nil {
		return err
	}
	for _, e := range evs {
		out.evs[store.Str(e, "target_id")] = append(out.evs[store.Str(e, "target_id")], e)
	}
	docs, err := a.d.Docs.List(ctx, documents.Query{Body: true})
	if err != nil {
		return err
	}
	for _, d := range docs {
		out.docs[d.ID] = d
	}
	items, err := k.Review().Items(ctx, "")
	if err != nil {
		return err
	}
	for _, it := range items {
		out.items[it.TargetID] = append(out.items[it.TargetID], it)
	}
	return nil
}

// violation makes one finding.
func violation(check, target, detail string) registry.Violation {
	return registry.Violation{Check: check, Target: target, Detail: detail}
}

// CheckABox checks the committed facts against the ontology.
func (a *abox) CheckABox(ctx context.Context, o *registry.Ontology) ([]registry.Violation, error) {
	data, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	var v []registry.Violation
	for _, id := range data.order {
		v = append(v, entityChecks(o, data.ents[id])...)
	}
	current := map[[2]string]map[string]bool{}
	var keys [][2]string
	for _, f := range data.facts {
		v = append(v, factChecks(ctx, o, data, f, current, &keys)...)
	}
	for _, key := range keys {
		p := o.Get(key[1]).(*registry.PropertyDef)
		if p.Cardinality == "one" && len(current[key]) > 1 {
			v = append(v, violation("cardinality", key[0], fmt.Sprintf("%d current values for functional %s",
				len(current[key]), p.Label)))
		}
	}
	return append(v, identityChecks(o, data)...), nil
}

// entityChecks checks one entity's class.
func entityChecks(o *registry.Ontology, e store.Row) []registry.Violation {
	cid := o.Resolve(store.Str(e, "class_id"))
	c, ok := o.Get(cid).(*registry.ClassDef)
	if !ok || c == nil || c.Status != "accepted" {
		return []registry.Violation{violation("tbox_refs", store.Str(e, "id"),
			fmt.Sprintf("entity %s has no active class", store.Str(e, "name")))}
	}
	chain := append([]string{cid}, o.Ancestors(cid)...)
	var out []registry.Violation
	for _, x := range chain {
		xc, _ := o.Get(x).(*registry.ClassDef)
		if xc != nil && anyIn(xc.DisjointWith, chain) {
			out = append(out, violation("disjoint", store.Str(e, "id"),
				store.Str(e, "name")+" is typed with disjoint classes"))
		}
	}
	return out
}

// anyIn tells whether any of xs is in set.
func anyIn(xs, set []string) bool {
	for _, x := range xs {
		if slices.Contains(set, x) {
			return true
		}
	}
	return false
}

// activeProperty returns the accepted property a fact names.
func activeProperty(o *registry.Ontology, id string) *registry.PropertyDef {
	p, ok := o.Get(o.Resolve(id)).(*registry.PropertyDef)
	if !ok || p == nil || p.Status != "accepted" {
		return nil
	}
	return p
}

// factChecks checks one committed fact and notes its current value.
func factChecks(ctx context.Context, o *registry.Ontology, data *aboxData, f store.Row,
	current map[[2]string]map[string]bool, keys *[][2]string) []registry.Violation {
	id := store.Str(f, "id")
	p := activeProperty(o, store.Str(f, "property_id"))
	s, ok := data.ents[store.Str(f, "subject_id")]
	if p == nil || !ok {
		return []registry.Violation{violation("tbox_refs", id, "assertion references a missing property or entity")}
	}
	var v []registry.Violation
	if !o.IsA(o.Resolve(store.Str(s, "class_id")), p.Domain) {
		v = append(v, violation("domain", id, fmt.Sprintf("%s is not in the domain of %s", store.Str(s, "name"),
			p.Label)))
	}
	v = append(v, valueChecks(o, data, f, p)...)
	if store.Str(f, "assertion_status") == "asserted" && store.Holds(ctx, f, "") &&
		store.Str(f, "valid_from") <= bitemporal.Today() {
		key := [2]string{store.Str(f, "subject_id"), p.ID}
		if current[key] == nil {
			current[key] = map[string]bool{}
			*keys = append(*keys, key)
		}
		val := store.Str(f, "object_id")
		if val == "" {
			val = store.Str(f, "value_norm")
		}
		current[key][val] = true
	}
	return append(v, provenanceChecks(data, f)...)
}

// valueChecks checks a fact's object or value against the property's range.
func valueChecks(o *registry.Ontology, data *aboxData, f store.Row, p *registry.PropertyDef) []registry.Violation {
	id := store.Str(f, "id")
	if p.Kind == "object" {
		ob, ok := data.ents[store.Str(f, "object_id")]
		if !ok || !o.IsA(o.Resolve(store.Str(ob, "class_id")), p.Range) {
			lab := p.Range
			if c, ok := o.Get(p.Range).(*registry.ClassDef); ok && c != nil {
				lab = c.Label
			}
			return []registry.Violation{violation("range", id, fmt.Sprintf("object of %s is not a %s", p.Label, lab))}
		}
		return nil
	}
	var v []registry.Violation
	want := p.Range
	if want == "string" {
		want = ""
	}
	dtype, _ := knowledge.Normalize(f["value"], want)
	if p.Range != "string" && !knowledge.Compatible(p.Range, dtype) {
		v = append(v, violation("datatype", id, fmt.Sprintf("%s: %s is not %s", p.Label, basic.Literal(f["value"]),
			p.Range)))
	}
	if !registry.Allows(p.Range, p.EnumValues, store.Str(f, "value_norm")) {
		v = append(v, violation("enum", id, fmt.Sprintf("%s: %s not allowed", p.Label,
			basic.Literal(store.Str(f, "value_norm")))))
	}
	return v
}

// provenanceChecks checks a fact's evidence and that no rejected fact is committed.
func provenanceChecks(data *aboxData, f store.Row) []registry.Violation {
	id := store.Str(f, "id")
	evs := data.evs[id]
	var v []registry.Violation
	if len(evs) == 0 {
		v = append(v, violation("provenance", id, "no evidence span"))
	}
	for _, e := range evs {
		d, ok := data.docs[store.Str(e, "doc_id")]
		body := []rune(d.Body)
		s, en := int(store.Int(e, "start")), int(store.Int(e, "end"))
		if !ok || s < 0 || en > len(body) || s > en || string(body[s:en]) != store.Str(e, "quote") {
			v = append(v, violation("provenance", id, "evidence span does not resolve to its quote"))
		}
	}
	if locked, ok := f["locked"].(bool); ok && !locked {
		for _, it := range data.items[id] {
			if it.Status == "rejected" {
				v = append(v, violation("human_locks", id, "a fact rejected by a reviewer is committed"))
				break
			}
		}
	}
	return v
}

// identityChecks finds two entities that share a declared key value.
func identityChecks(o *registry.Ontology, data *aboxData) []registry.Violation {
	var v []registry.Violation
	for _, c := range o.ActiveClasses() {
		if c.Key == nil || *c.Key == "" {
			continue
		}
		seen := map[string]string{}
		for _, f := range data.facts {
			sid := store.Str(f, "subject_id")
			if store.Str(f, "property_id") != *c.Key || store.Str(f, "assertion_status") != "asserted" {
				continue
			}
			if _, ok := data.ents[sid]; !ok {
				continue
			}
			vn := store.Str(f, "value_norm")
			if other, ok := seen[vn]; !ok {
				seen[vn] = sid
			} else if other != sid {
				v = append(v, violation("identity", sid, fmt.Sprintf("key %s shared with %s", vn, other)))
			}
		}
	}
	return v
}

// How each domain clones its part of a namespace and erases it, and how a namespace is filled with a sample.

// storePart clones the bitemporal store of a domain. passive marks a domain that writes on its own accord, whose rows
// do not make a namespace used. after settles what must not be copied as it was. uncloned are tables that a clone goes
// without and that are erased all the same.
type storePart struct {
	name     string
	st       *store.Store
	passive  bool
	uncloned []*store.Table
	keep     func(ctx context.Context, from scope.Scope, asOf string) (func(kind string, r store.Row) bool, error)
	after    func(ctx context.Context, from, to *store.Store) error
}

// Name names the domain.
func (p storePart) Name() string { return p.name }

// First is the time of the domain's oldest version.
func (p storePart) First(ctx context.Context, s scope.Scope) (string, error) {
	if p.passive {
		return "", nil
	}
	st, err := p.st.For(ctx, s)
	if err != nil {
		return "", err
	}
	return st.FirstKnown(ctx)
}

// Clone copies the domain's rows and versions.
func (p storePart) Clone(ctx context.Context, from, to scope.Scope, asOf string) (int, error) {
	dst, err := p.st.For(ctx, to)
	if err != nil {
		return 0, err
	}
	o := store.CloneOptions{AsOf: asOf}
	if p.keep != nil {
		if o.Keep, err = p.keep(ctx, from, asOf); err != nil {
			return 0, err
		}
	}
	n, err := dst.CloneFrom(ctx, from, o)
	if err != nil || p.after == nil {
		return n, err
	}
	src, err := p.st.For(ctx, from)
	if err != nil {
		return n, err
	}
	return n, p.after(dst.Acting(ctx, "system", "clone", "cloned from "+from.Namespace, false), src, dst)
}

// Erase deletes the domain's rows and versions.
func (p storePart) Erase(ctx context.Context, s scope.Scope) error {
	st, err := p.st.For(ctx, s)
	if err != nil {
		return err
	}
	return st.Clear(ctx, p.uncloned...)
}

// timedPart clones a domain that keeps its rows by instants of its own.
type timedPart struct {
	name  string
	first func(ctx context.Context, s scope.Scope) (time.Time, error)
	clone func(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error)
	erase func(ctx context.Context, s scope.Scope) error
}

// Name names the domain.
func (p timedPart) Name() string { return p.name }

// First is the time of the domain's oldest row.
func (p timedPart) First(ctx context.Context, s scope.Scope) (string, error) {
	t, err := p.first(ctx, s)
	if err != nil || t.IsZero() {
		return "", err
	}
	return bitemporal.Micros(t), nil
}

// Clone copies the domain's rows.
func (p timedPart) Clone(ctx context.Context, from, to scope.Scope, asOf string) (int, error) {
	at, err := time.Parse(time.RFC3339Nano, asOf)
	if err != nil {
		return 0, err
	}
	return p.clone(ctx, from, to, at)
}

// Erase deletes the domain's rows.
func (p timedPart) Erase(ctx context.Context, s scope.Scope) error { return p.erase(ctx, s) }

// rulesPart erases the rules of a namespace. A clone starts without rules, so there is nothing to clone.
type rulesPart struct{ d *Domains }

// Name names the domain.
func (p rulesPart) Name() string { return "rules" }

// First is empty: rules alone do not make a namespace used.
func (p rulesPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies nothing.
func (p rulesPart) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, nil
}

// Erase deletes the rules with their runs and connections.
func (p rulesPart) Erase(ctx context.Context, s scope.Scope) error {
	r, err := p.d.Rules.For(ctx, s)
	if err != nil {
		return err
	}
	return r.Erase(ctx)
}

// limitsPart erases the rate limits of a namespace. A clone starts without them, so there is nothing to clone.
type limitsPart struct{ d *Domains }

// Name names the domain.
func (p limitsPart) Name() string { return "llm" }

// First is empty: limits alone do not make a namespace used.
func (p limitsPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies nothing.
func (p limitsPart) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, nil
}

// Erase deletes the limits.
func (p limitsPart) Erase(ctx context.Context, s scope.Scope) error { return p.d.LLM.Erase(ctx, s) }

// testsPart erases the answer tests that belong to a namespace. A clone starts without them.
type testsPart struct{ d *Domains }

// Name names the domain.
func (p testsPart) Name() string { return "answertests" }

// First is empty: tests alone do not make a namespace used.
func (p testsPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies nothing.
func (p testsPart) Clone(context.Context, scope.Scope, scope.Scope, string) (int, error) {
	return 0, nil
}

// Erase deletes them with their runs.
func (p testsPart) Erase(ctx context.Context, s scope.Scope) error { return p.d.Tests.Leave(ctx, s) }

// accessPart is who has a role on a namespace. A clone gets the roles of today, whatever moment it is a clone of: one
// of last month must not give back a role that somebody has lost since.
type accessPart struct{ d *Domains }

// Name names the domain.
func (p accessPart) Name() string { return "access" }

// First is empty: roles alone do not make a namespace used.
func (p accessPart) First(context.Context, scope.Scope) (string, error) { return "", nil }

// Clone copies the roles.
func (p accessPart) Clone(ctx context.Context, from, to scope.Scope, _ string) (int, error) {
	return p.d.Access.CopyNamespace(ctx, from.Tenant, from.Namespace, to.Namespace)
}

// Erase takes the roles back.
func (p accessPart) Erase(ctx context.Context, s scope.Scope) error {
	return p.d.Access.LeaveNamespace(ctx, s.Tenant, s.Namespace)
}

// openNamespaces opens the namespaces domain over every other one, as two layers: the documents, and the knowledge read
// from them. The spend ledger is left out, since a clone spent nothing, and so are the queue and the search documents,
// which are built from the clone's own rows.
func (d *Domains) openNamespaces(context.Context, Options) error {
	documents := namespaces.Layer{Name: "documents", Parts: []namespaces.Part{
		storePart{name: "ingest", st: d.Ingest.Store(), after: ingest.CloseClonedRuns},
	}}
	knowledge := namespaces.Layer{Name: "knowledge", Parts: []namespaces.Part{
		timedPart{name: "settings", first: d.Settings.Store.First, clone: d.Settings.Store.Clone,
			erase: d.Settings.Store.Erase},
		storePart{name: "registry", st: d.RegStore, keep: withoutList, uncloned: registry.Derived()},
		storePart{name: "knowledge", st: d.Knowledge.Store(), uncloned: knowledge.RuleTables()},
		storePart{name: "extraction", st: d.Extraction.St, after: extraction.CloseClonedRuns,
			keep: ofKnownDocs(d.knownDocs)},
		storePart{name: "review", st: d.Review.Store()},
		storePart{name: "alerts", st: d.Alerts.Store(), passive: true},
		storePart{name: "livedocs", st: d.LiveDocs.Home, passive: true, after: livedocs.CloseCloned},
		storePart{name: "clusters", st: d.Clusters.Home, passive: true, keep: withoutWordings,
			after: clusters.CloseCloned},
		storePart{name: "records", st: d.Records.Home, passive: true, after: records.CloseCloned},
		storePart{name: "taxonomies", st: d.Taxonomies.Home, passive: true, after: taxonomies.CloseCloned},
		timedPart{name: "reasoner", first: d.Reasoner.Store.First, clone: d.Reasoner.Store.Clone,
			erase: d.Reasoner.Store.Erase},
		accessPart{d},
	}}
	d.Namespaces = &namespaces.Service{Home: d.RegStore, Jobs: d.Jobs, Done: d.cloned,
		Layers:   []namespaces.Layer{documents, knowledge},
		Uncloned: []namespaces.Part{rulesPart{d}, limitsPart{d}, testsPart{d}},
		Leaving:  d.leaving, Left: d.left,
		Forget: func(ctx context.Context, s scope.Scope) error { return d.Tests.Forget(ctx, s) },
		Closed: func(ctx context.Context, s scope.Scope, by string) error {
			return d.Access.NamespaceDeleted(ctx, s.Tenant, s.Namespace, by)
		}}
	d.Namespaces.Served = func(ctx context.Context) ([]scope.Scope, error) { return d.Search.Scopes(ctx) }
	return nil
}

// withoutList leaves the tenant's list of namespaces out of a clone of the default namespace.
func withoutList(context.Context, scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(kind string, r store.Row) bool {
		return kind != store.KV.Name || store.Str(r, "key") != namespaces.ListKey
	}, nil
}

// withoutWordings leaves out of a clone what the clusters make again from its documents.
func withoutWordings(context.Context, scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(kind string, _ store.Row) bool { return clusters.ClonedTables(kind) }, nil
}

// knownDocs returns the ids of the documents that a scope knew at a moment, or knows now when the document store keeps
// no history.
func (d *Domains) knownDocs(ctx context.Context, s scope.Scope, asOf string) (map[string]bool, error) {
	p := bitemporal.Point{TxAt: asOf}
	if !d.Docs.Store.Capabilities().History {
		p = bitemporal.Point{}
	}
	docs, err := d.Docs.List(store.WithView(scope.With(ctx, s), p), documents.Query{})
	have := make(map[string]bool, len(docs))
	for _, x := range docs {
		have[x.ID] = true
	}
	return have, err
}

// ofKnownDocs keeps, of the unmapped words, which carry no time, those of documents that were known at the moment. The
// document store is asked by id only.
func ofKnownDocs(at func(context.Context, scope.Scope, string) (map[string]bool, error)) func(context.Context,
	scope.Scope, string) (func(string, store.Row) bool, error) {
	return func(ctx context.Context, from scope.Scope, asOf string) (func(string, store.Row) bool, error) {
		have, err := at(ctx, from, asOf)
		return func(kind string, r store.Row) bool {
			return kind != extraction.Unmapped.Name || r["doc_id"] == nil || have[store.Str(r, "doc_id")]
		}, err
	}
}

// Enter notes that the context's scope is served, before a request does anything in it, and returns the context to go
// on with. In a namespace that nobody made or filled, one that only reads is a visit, which leaves nothing there. One
// that writes makes the namespace, which takes the same right as making it by name. One that was deleted lets nobody in
// (namespaces.ErrGone). Another process may have deleted it a moment ago, so this is asked every time. A caller that
// takes only what is there, such as a screen of the workbench, gets into no namespace that nobody made or filled.
func (d *Domains) Enter(ctx context.Context, reads, onlyThere bool) (context.Context, error) {
	sc := scope.Of(ctx)
	listed, err := d.Namespaces.Listed(ctx, sc)
	if err == nil && !listed && onlyThere {
		err = d.there(ctx, sc)
	}
	if err != nil || d.Search.Touched(sc) {
		return ctx, err
	}
	used, err := d.used(ctx, sc)
	if err != nil {
		return ctx, err
	}
	if !used && reads {
		return scope.Visit(ctx), nil
	}
	if !used {
		if err := mayMake(ctx, sc); err != nil {
			return ctx, err
		}
	}
	return ctx, d.Search.Touch(ctx, sc)
}

// there refuses a scope that is not on the list and has no documents either. Another document store may hold some for a
// namespace that nobody listed.
func (d *Domains) there(ctx context.Context, sc scope.Scope) error {
	missing := d.Namespaces.Holds(ctx, sc)
	if !errors.Is(missing, namespaces.ErrGone) {
		return missing
	}
	docs, err := d.Docs.List(ctx, documents.Query{Limit: 1})
	if err != nil || len(docs) > 0 {
		return err
	}
	return missing
}

// mayMake refuses whoever may not make a namespace.
func mayMake(ctx context.Context, sc scope.Scope) error {
	ok, _, err := access.May(ctx, access.OntologyEdit, access.Resource{Tenant: sc.Tenant, Namespace: sc.Namespace})
	if err != nil || ok {
		return err
	}
	return fault.NotFound("there is no namespace %q, and making one needs the "+
		"right to edit the ontology", sc.Namespace)
}

// used tells whether a scope is on its tenant's list, was written into before, or has documents, which another document
// store may hold for a namespace that nobody listed.
func (d *Domains) used(ctx context.Context, sc scope.Scope) (bool, error) {
	if listed, err := d.Namespaces.Listed(ctx, sc); listed || err != nil {
		return listed, err
	}
	served, err := d.Search.Scopes(ctx)
	if err != nil || slices.Contains(served, sc) {
		return err == nil, err
	}
	docs, err := d.Docs.List(ctx, documents.Query{Limit: 1})
	return len(docs) > 0, err
}

// leaving takes the words of a namespace that is about to be erased out of the answers that quote them.
func (d *Domains) leaving(ctx context.Context, s scope.Scope) error {
	have, err := d.knownDocs(ctx, s, bitemporal.Today())
	if err != nil {
		return err
	}
	return d.Tests.Erase(ctx, s, slices.Collect(maps.Keys(have)))
}

// left empties the search documents of an erased namespace, deletes the files that wait to be read, and forgets that it
// was ever served.
func (d *Domains) left(ctx context.Context, s scope.Scope) error {
	if err := d.eraseFiles(ctx, s.Key()+"/"); err != nil {
		return err
	}
	if err := d.filled(ctx, s); err != nil {
		return err
	}
	return d.Search.Leave(ctx, s)
}

// cloned makes a namespace that was copied or filled with a sample known to the rest, and has what is worked out from
// documents made for it.
func (d *Domains) cloned(ctx context.Context, s scope.Scope) error {
	if err := d.filled(ctx, s); err != nil {
		return err
	}
	return d.checkDocuments(ctx, s)
}

// filled makes a namespace that was filled known to the rest: its search documents are built and its settings read
// afresh.
func (d *Domains) filled(ctx context.Context, s scope.Scope) error {
	d.Settings.Resolver.Forget(s)
	ctx = scope.With(ctx, s)
	if err := d.Search.Touch(ctx, s); err != nil {
		return err
	}
	b, err := d.Search.For(ctx)
	if err != nil {
		return err
	}
	_, err = b.Reindex(ctx, nil)
	return err
}

// Clusters over the other domains: the documents come from the document store, and a pinned cluster is written to the
// graph as an entity of the class Pattern or Topic.

// openClusters opens the clusters over the documents and the graph.
func (d *Domains) openClusters(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, clusters.Schema, clusters.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, clusters.Tables...)
	if err != nil {
		return err
	}
	d.Clusters = &clusters.Service{Home: st, Jobs: d.Jobs, Docs: d.Docs, Graph: clusterGraph{d},
		Fields: patternFields{d}, Embedder: d.meaning, LLM: d.Gen,
		Labels: []clusters.Labels{subjectLabels{d}, clusters.ByField{Docs: d.Docs}}}
	d.Clusters.Labels = append(d.Clusters.Labels, clusters.ByLabel{Of: d.Clusters})
	return nil
}

// meaning is the embedding model of the context's scope, nil when the search works without one.
func (d *Domains) meaning(ctx context.Context) (docs.Embedder, error) {
	if kset.Effective(ctx).GetSearch().GetEmbedder() != "llm" || !kset.LLMOn(ctx, "embed") {
		return nil, nil
	}
	return d.embedder(ctx)
}

// meaningFor is the same model for a run, whose budget pays for it.
func (d *Domains) meaningFor(ctx context.Context, runID string, budgetUSD float64) (docs.Embedder, error) {
	e, err := d.meaning(ctx)
	if e == nil || err != nil {
		return nil, err
	}
	return search.ForRun(e, runID, budgetUSD), nil
}

// clusterGraph is the graph as the clusters write to it.
type clusterGraph struct{ d *Domains }

// The words of the ontology for clusters.
const (
	patternClass = "Pattern"
	topicClass   = "Topic"
	followsLabel = "follows pattern"
	aboutLabel   = "is about topic"
	partLabel    = "part of topic"

	clusterAuthor = "argus"
	fewQuotes     = 3   // the documents that a linking fact quotes
	docsAtOnce    = 200 // connected in one go
)

// clusterWords are the class of a kind and the property that links entities to it, with what they mean.
func clusterWords(k clusterspb.Kind) (class, means, property, says string) {
	if k == clusterspb.Kind_KIND_TOPIC {
		return topicClass, "Documents that mean about the same, kept from the Clusters screen", aboutLabel,
			"Is named in documents of the topic"
	}
	return patternClass, "Documents with the same wording that differ in a few places, kept from the Clusters screen",
		followsLabel, "Is named in documents that follow the pattern"
}

// ontology is the current ontology of the context's scope.
func (g clusterGraph) ontology(ctx context.Context) (*registry.Ontology, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	return reg.Ontology(ctx, "")
}

// classOf is the class of a kind, nil when the ontology has none.
func classOf(o *registry.Ontology, k clusterspb.Kind) *registry.ClassDef {
	label, _, _, _ := clusterWords(k)
	for _, c := range o.ActiveClasses() {
		if strings.EqualFold(c.Label, label) {
			return c
		}
	}
	return nil
}

// linkOf is the property with a label from a class to another, nil when the ontology has none.
func linkOf(o *registry.Ontology, label, from, to string) *registry.PropertyDef {
	for _, p := range o.ActiveProperties("object") {
		if strings.EqualFold(p.Label, label) && o.IsA(from, p.Domain) && o.IsA(to, p.Range) {
			return p
		}
	}
	return nil
}

// Classes counts the documents that name entities of each class. The suggested class is the one that most documents
// name exactly one entity of.
func (g clusterGraph) Classes(ctx context.Context, docs []string) ([]*clusterspb.LinkClass, error) {
	o, err := g.ontology(ctx)
	if err != nil {
		return nil, err
	}
	named, err := g.named(ctx, docs)
	if err != nil {
		return nil, err
	}
	in, one := perClass(named)
	var out []*clusterspb.LinkClass
	for _, c := range o.ActiveClasses() {
		if in[c.ID] > 0 && c.Label != patternClass && c.Label != topicClass {
			out = append(out, &clusterspb.LinkClass{Id: c.ID, Label: c.Label,
				Documents: int32(in[c.ID])}) //nolint:gosec // few
		}
	}
	slices.SortStableFunc(out, func(a, b *clusterspb.LinkClass) int { return cmp.Compare(b.Documents, a.Documents) })
	var most *clusterspb.LinkClass
	for _, c := range out {
		if most == nil || one[c.Id] > one[most.Id] {
			most = c
		}
	}
	if most != nil && 2*one[most.Id] > len(docs) {
		most.Suggested = true
	}
	return out, nil
}

// perClass counts the documents that name entities of each class, and those that name exactly one.
func perClass(named map[string][]store.Row) (in, one map[string]int) {
	in, one = map[string]int{}, map[string]int{}
	for _, es := range named {
		n := map[string]int{}
		for _, e := range es {
			n[store.Str(e, "class_id")]++
		}
		for c, k := range n {
			in[c]++
			if k == 1 {
				one[c]++
			}
		}
	}
	return in, one
}

// named are the active entities that documents mention, each once per document.
func (g clusterGraph) named(ctx context.Context, docs []string) (map[string][]store.Row, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]store.Row{}
	for some := range slices.Chunk(docs, docsAtOnce) {
		ms, err := k.Store().Rows(ctx, knowledge.Mentions, store.Query{Where: expr.In("doc_id", some...),
			Order: []expr.Order{expr.Asc("doc_id"), expr.Asc("start"), expr.Asc("id")}})
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(ms))
		for _, m := range ms {
			ids = append(ids, store.Str(m, "entity_id"))
		}
		es, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.In("id", ids...),
			expr.Eq("status", "active"))})
		if err != nil {
			return nil, err
		}
		by := map[string]store.Row{}
		for _, e := range es {
			by[store.Str(e, "id")] = e
		}
		seen := map[[2]string]bool{}
		for _, m := range ms {
			doc, id := store.Str(m, "doc_id"), store.Str(m, "entity_id")
			if e := by[id]; e != nil && !seen[[2]string{doc, id}] {
				seen[[2]string{doc, id}] = true
				out[doc] = append(out[doc], e)
			}
		}
	}
	return out, nil
}

// Add makes the entity of a cluster. The first cluster of a kind adds its class to the ontology, and the first one that
// links a class adds the property. A name that another cluster has gets a number.
func (g clusterGraph) Add(ctx context.Context, n clusters.Node) (string, error) {
	class, err := g.prepare(ctx, n)
	if err != nil {
		return "", err
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", err
	}
	name, err := freeName(ctx, k, class, n.Name)
	if err != nil {
		return "", err
	}
	origin := "human"
	if n.Author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT || access.ByAgent(ctx) {
		origin = access.Agent
	}
	return k.AddEntity(ctx, knowledge.NewEntity{ClassID: class, Name: name, Origin: origin, Author: n.Author.GetId()})
}

// freeName is a name that no entity of a class has.
func freeName(ctx context.Context, k *knowledge.Knowledge, class, name string) (string, error) {
	es, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", class),
		knowledge.Present)})
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, e := range es {
		taken[strings.ToLower(store.Str(e, "name"))] = true
	}
	free := name
	for i := 2; taken[strings.ToLower(free)]; i++ {
		free = fmt.Sprintf("%s (%d)", name, i)
	}
	return free, nil
}

// prepare makes sure that the ontology has the words for a cluster, and returns its class.
func (g clusterGraph) prepare(ctx context.Context, n clusters.Node) (string, error) {
	o, err := g.ontology(ctx)
	if err != nil {
		return "", err
	}
	label, means, property, says := clusterWords(n.Kind)
	if c, ok := o.Get(n.LinkClass).(*registry.ClassDef); n.LinkClass != "" && (!ok || c.Status != "accepted") {
		return "", fault.Invalid("there is no class %s to link", n.LinkClass)
	}
	class := classOf(o, n.Kind)
	if class == nil {
		if o, err = g.edit(ctx, n, registry.Op{"op": "add_class", "label": label, "definition": means}); err != nil {
			return "", err
		}
		if class = classOf(o, n.Kind); class == nil {
			return "", fault.Invalid("the class %s could not be added", label)
		}
	}
	if n.LinkClass != "" && linkOf(o, property, n.LinkClass, class.ID) == nil {
		if _, err := g.edit(ctx, n, registry.Op{"op": "add_property", "kind": "object", "label": property,
			"definition": says, "domain": n.LinkClass, "range": class.ID}); err != nil {
			return "", err
		}
	}
	return class.ID, nil
}

// edit changes the ontology on behalf of whoever pins a cluster, and returns it as it is then.
func (g clusterGraph) edit(ctx context.Context, n clusters.Node, op registry.Op) (*registry.Ontology, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	kind := "human"
	if n.Author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT || access.ByAgent(ctx) {
		kind = access.Agent
	}
	got, err := r.Edit(ctx, []registry.Op{op}, kind, n.Author.GetId(), "a cluster was pinned")
	if err != nil {
		return nil, err
	}
	if len(got.Failed) > 0 {
		return nil, fault.Invalid("the ontology does not take the words for clusters: %s", got.Failed[0].Error)
	}
	return g.ontology(ctx)
}

// Known finds the entity of a cluster, through merges.
func (g clusterGraph) Known(ctx context.Context, entity string) (string, string, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", "", err
	}
	e, err := k.Entity(ctx, entity)
	if err != nil || e == nil || !knowledge.IsPresent(e) {
		return "", "", err
	}
	return store.Str(e, "id"), store.Str(e, "name"), nil
}

// Connect brings the mentions of a cluster and the links to it in line with its documents.
func (g clusterGraph) Connect(ctx context.Context, n clusters.Node, docs []string,
	places func(docs []string) (map[string]clusters.Place, error)) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	e, err := k.Entity(ctx, n.Entity)
	if err != nil || len(docs) == 0 || !knowledge.IsPresent(e) {
		return err
	}
	missing, err := unnamedIn(ctx, k, n.Entity, docs)
	if err != nil {
		return err
	}
	for some := range slices.Chunk(missing, docsAtOnce) {
		at, err := places(some)
		if err != nil {
			return err
		}
		var spans []knowledge.Span
		for _, d := range some {
			if at[d].Quote != "" {
				spans = append(spans, spanOf(at[d]))
			}
		}
		if err := k.Mention(ctx, n.Entity, store.Str(e, "class_id"), clusterAuthor, spans); err != nil {
			return err
		}
	}
	return g.link(ctx, k, n, store.Str(e, "class_id"), docs, places)
}

// unnamedIn are the documents that are no evidence of a cluster yet.
func unnamedIn(ctx context.Context, k *knowledge.Knowledge, entity string, docs []string) ([]string, error) {
	where := expr.Eq("entity_id", entity)
	if len(docs) <= docsAtOnce {
		where = expr.And(where, expr.In("doc_id", docs...))
	}
	have, err := k.Store().Distinct(ctx, knowledge.Mentions, where, "doc_id")
	return slices.DeleteFunc(slices.Clone(docs), func(d string) bool { return have[d] }), err
}

// spanOf is a place as evidence.
func spanOf(p clusters.Place) knowledge.Span {
	return knowledge.Span{DocID: p.DocID, Start: p.Start, End: p.End, Quote: p.Quote}
}

// link writes a fact for every entity of the linked class that the documents name and that has none yet, not even one
// that somebody rejected.
func (g clusterGraph) link(ctx context.Context, k *knowledge.Knowledge, n clusters.Node, class string, docs []string,
	places func(docs []string) (map[string]clusters.Place, error)) error {
	if n.LinkClass == "" {
		return nil
	}
	o, err := g.ontology(ctx)
	if err != nil {
		return err
	}
	_, _, label, _ := clusterWords(n.Kind)
	p := linkOf(o, label, n.LinkClass, class)
	if p == nil {
		return nil
	}
	have := map[any]bool{}
	for some := range slices.Chunk(docs, docsAtOnce) {
		named, err := g.named(ctx, some)
		if err != nil {
			return err
		}
		if err := linked(ctx, k, p.ID, n.Entity, named, have); err != nil {
			return err
		}
		by, quoted := quotedIn(some, named, func(e store.Row) bool {
			id := store.Str(e, "id")
			return id != n.Entity && !have[id] && o.IsA(store.Str(e, "class_id"), n.LinkClass)
		})
		if len(by) == 0 {
			continue
		}
		at, err := places(quoted)
		if err != nil {
			return err
		}
		for _, id := range slices.Sorted(maps.Keys(by)) {
			have[id] = true
			if err := g.write(ctx, k, n.Entity, id, p.ID, by[id], at); err != nil {
				return err
			}
		}
	}
	return nil
}

// linked adds those of some entities that have a fact about a cluster.
func linked(ctx context.Context, k *knowledge.Knowledge, property, cluster string, named map[string][]store.Row,
	have map[any]bool) error {
	about := map[string]bool{}
	for _, es := range named {
		for _, e := range es {
			about[store.Str(e, "id")] = true
		}
	}
	got, err := k.Store().Distinct(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", property),
		expr.Eq("object_id", cluster), expr.Ne("status", "retracted"),
		expr.In("subject_id", slices.Sorted(maps.Keys(about))...)), "subject_id")
	maps.Copy(have, got)
	return err
}

// quotedIn are the first documents that name each entity to link, and all of them together.
func quotedIn(docs []string, named map[string][]store.Row, links func(e store.Row) bool) (map[string][]string,
	[]string) {
	by, all := map[string][]string{}, []string{}
	for _, doc := range docs {
		for _, e := range named[doc] {
			if id := store.Str(e, "id"); links(e) && len(by[id]) < fewQuotes {
				by[id], all = append(by[id], doc), append(all, doc)
			}
		}
	}
	return by, all
}

// write writes a fact about a cluster, with the documents it comes from.
func (g clusterGraph) write(ctx context.Context, k *knowledge.Knowledge, cluster, subject, property string,
	docs []string, at map[string]clusters.Place) error {
	f := knowledge.FactIn{SubjectID: subject, PropertyID: property, ObjectID: cluster, Confidence: 1,
		Features: map[string]any{knowledge.ClusterFeature: cluster}}
	for _, d := range docs {
		if at[d].Quote != "" {
			f.Evidence = append(f.Evidence, spanOf(at[d]))
		}
	}
	if len(f.Evidence) == 0 {
		return nil
	}
	_, err := k.AddFound(ctx, knowledge.SuggestedFact{Fact: f}, clusterAuthor)
	return err
}

// Join says that a pattern is part of a topic, once.
func (g clusterGraph) Join(ctx context.Context, pattern, topic clusters.Node, at clusters.Place) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	o, err := g.ontology(ctx)
	if err != nil {
		return err
	}
	from, to := classOf(o, clusterspb.Kind_KIND_PATTERN), classOf(o, clusterspb.Kind_KIND_TOPIC)
	if from == nil || to == nil {
		return nil
	}
	p := linkOf(o, partLabel, from.ID, to.ID)
	if p == nil {
		if o, err = g.edit(ctx, topic, registry.Op{"op": "add_property", "kind": "object", "label": partLabel,
			"definition": "Most documents of the pattern are in the topic", "domain": from.ID,
			"range": to.ID}); err != nil {
			return err
		}
		if p = linkOf(o, partLabel, from.ID, to.ID); p == nil {
			return nil
		}
	}
	n, err := k.Store().Count(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", p.ID),
		expr.Eq("subject_id", pattern.Entity), expr.Eq("object_id", topic.Entity), expr.Ne("status", "retracted")))
	if err != nil || n > 0 {
		return err
	}
	return g.write(ctx, k, topic.Entity, pattern.Entity, p.ID, []string{at.DocID},
		map[string]clusters.Place{at.DocID: at})
}

// Withdraw takes a cluster out of the graph.
func (g clusterGraph) Withdraw(ctx context.Context, entity string, by *commonv1.Author) (bool, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return false, err
	}
	kind := "human"
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		kind = access.Agent
	}
	return k.WithdrawCluster(ctx, entity, kind, by.GetId())
}

// Part takes documents away from a cluster in the graph.
func (g clusterGraph) Part(ctx context.Context, entity string, docs []string, by *commonv1.Author) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	kind := "human"
	if by.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		kind = access.Agent
	}
	return k.PartCluster(ctx, entity, kind, by.GetId(), docs)
}

// patternFields has the records domain take the documents of patterns that were read.
type patternFields struct{ d *Domains }

// Make starts a kind of records.
func (p patternFields) Make(ctx context.Context, sc scope.Scope, r clusters.Reading, docs []string,
	by *commonv1.Author) (string, error) {
	m := records.FormKind{Name: r.Name, Form: r.Form}
	for _, f := range r.Fields {
		m.Rules = append(m.Rules, records.RuleFor(f.Name, f.Thing, f.Called, f.About))
	}
	return p.d.Records.Make(ctx, sc, m, docs, by)
}

// Keep says which documents are of the kind.
func (p patternFields) Keep(ctx context.Context, sc scope.Scope, kind string, docs []string) error {
	return p.d.Records.Keep(ctx, sc, kind, docs)
}

// Drop forgets the kind.
func (p patternFields) Drop(ctx context.Context, sc scope.Scope, kind string) error {
	return p.d.Records.Drop(ctx, sc, kind)
}

// subjectLabels are the subjects of the taxonomies as groups for the clusters.
type subjectLabels struct{ d *Domains }

// By is the subject.
func (subjectLabels) By() clusterspb.By { return clusterspb.By_BY_SUBJECT }

// Choices are the taxonomies that have subjects, the one with the most filed documents first.
func (l subjectLabels) Choices(ctx context.Context) ([]*clusterspb.Choice, error) {
	all, err := l.d.Taxonomies.All(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	var out []*clusterspb.Choice
	for _, t := range all.Taxonomies {
		if t.SubjectCount == 0 {
			continue
		}
		c := &clusterspb.Choice{Of: t.Id, Name: t.Name, About: t.Purpose, Groups: t.SubjectCount,
			Levels: max(1, t.Measures.GetLevels())}
		if t.Documents > 0 {
			c.Share = float64(t.Filed) / float64(t.Documents)
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b *clusterspb.Choice) int { return cmp.Compare(b.Share, a.Share) })
	return out, nil
}

// Tree reads the subjects of a taxonomy.
func (l subjectLabels) Tree(ctx context.Context, of string) (*clusters.Tree, error) {
	all, err := l.d.Taxonomies.All(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	for _, t := range all.Taxonomies {
		if t.Id != of {
			continue
		}
		tree, version, err := l.d.Taxonomies.Tree(ctx, scope.Of(ctx), of)
		if err != nil {
			return nil, err
		}
		out := &clusters.Tree{Name: t.Name, Version: version}
		for _, s := range tree.Subjects {
			out.Groups = append(out.Groups, clusters.Label{ID: s.ID, Parent: s.Parent, Name: s.Label,
				About: s.Definition})
		}
		return out, nil
	}
	return nil, fault.Invalid("there is no taxonomy %s any more", of)
}

// Changed reads the documents that were filed. A document counts under one subject: where a person put it, else where
// it fits best.
func (l subjectLabels) Changed(ctx context.Context, of, after string, limit int) ([]clusters.Labelled, string, bool,
	error) {
	filed, next, err := l.d.Taxonomies.FiledAfter(ctx, scope.Of(ctx), of, after, limit)
	if err != nil {
		return nil, "", false, err
	}
	out := make([]clusters.Labelled, len(filed))
	for i, f := range filed {
		out[i].Doc = f.DocID
		if len(f.Places) > 0 {
			out[i].Label = slices.MaxFunc(f.Places, func(a, b taxonomies.FiledPlace) int {
				if a.ByPerson != b.ByPerson {
					if a.ByPerson {
						return 1
					}
					return -1
				}
				return cmp.Compare(a.Score, b.Score)
			}).Subject
		}
	}
	return out, next, len(filed) > 0, nil
}

// What the registry's exports say besides the ontology: the instances, with their review state.

// exports is what an export says besides the ontology.
type exports struct {
	d *Domains
}

var _ registry.Extras = (*exports)(nil)

// ReviewTags returns the review tags of classes and properties.
func (x *exports) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	r, err := x.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	return r.SchemaTags(ctx)
}

// Instances writes the instance graph, as Turtle or JSON-LD.
func (x *exports) Instances(ctx context.Context, o *registry.Ontology, format string, withReview bool) (string,
	error) {
	g, err := (&abox{d: x.d}).Graph(ctx, o)
	if err != nil {
		return "", err
	}
	if withReview {
		if err := x.review(ctx, g); err != nil {
			return "", err
		}
	}
	if format == "instances" {
		return cmp.Or(g.Turtle(), "\n"), nil
	}
	return rdf.JSONLD(g)
}

// review says on every entity of the graph what review state it is in (instance_review).
func (x *exports) review(ctx context.Context, g *rdf.Graph) error {
	k, err := x.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return err
	}
	tags, err := x.tags(ctx)
	if err != nil {
		return err
	}
	typ := rdf.I(rdf.RDF + "type")
	annotate(g, ents, tags, func(id string) (rdf.Term, bool) {
		u := rdf.I(rdf.RES + id)
		return u, len(g.Objects(u, typ)) > 0
	})
	return nil
}

// tags reads the review tag rows by their target.
func (x *exports) tags(ctx context.Context) (map[string]store.Row, error) {
	r, err := x.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.Store().Rows(ctx, review.ReviewTags, store.Query{})
	if err != nil {
		return nil, err
	}
	tags := map[string]store.Row{}
	for _, t := range rows {
		tags[store.Str(t, "target_id")] = t
	}
	return tags, nil
}

// annotate writes the review state of every row (an entity or a fact) that node finds in the graph.
func annotate(g *rdf.Graph, rows []store.Row, tags map[string]store.Row, node func(id string) (rdf.Term, bool)) {
	rev := func(n string) rdf.Term { return rdf.I(rdf.REV + n) }
	first := true
	for _, e := range rows {
		u, ok := node(store.Str(e, "id"))
		if !ok {
			continue
		}
		if first {
			registry.ReviewVocabulary(g)
			first = false
		}
		t, ok := tags[store.Str(e, "id")]
		tag := registry.TagOf(store.Str(e, "id"), store.Str(e, "origin"), store.Str(e, "status"), nil)
		if ok {
			tag = store.Str(t, "tag")
		}
		g.Add(u, rev("status"), rev(tag))
		if ok && store.Str(t, "by") != "" {
			g.Add(u, rev("reviewedBy"), rdf.L(store.Str(t, "by")))
		}
		if ok && store.Str(t, "at") != "" {
			g.Add(u, rev("reviewedAt"), rdf.DateTime(store.Str(t, "at")))
		}
	}
}

// Following in the background. A save that started rules or that live documents may rest on only says so, and does not
// wait until the runs are made or the check is filed. There is one follower per scope at a time. When it fails, for
// example because the queue does not answer, it tries again later. The matches are saved, so nothing gets lost, and
// nothing runs while nothing happens.

// The first new try comes after firstRetry, each one after waits twice as long, up to lastRetry.
const (
	firstRetry = 15 * time.Second
	lastRetry  = 30 * time.Minute
)

// checkRest is how long the check for changed documents rests before it looks again. While many documents are saved
// or read, each save asks for a check, and a check counts the documents.
const checkRest = time.Second

// follower is the state of one scope: at work, with more to do after, or waiting for its next try.
type follower struct {
	busy  bool
	again bool
	wait  time.Duration
	timer *time.Timer
}

// followers holds the scopes where something is to be done.
type followers struct {
	step   string        // for the telemetry, a fixed word
	what   string        // for the log
	rest   time.Duration // between a look and the next one at the same scope
	do     func(ctx context.Context, s scope.Scope) error
	ctx    context.Context //nolint:containedctx // it ends the work of every scope at once
	cancel context.CancelFunc
	mu     sync.Mutex
	of     map[scope.Scope]*follower
	done   sync.WaitGroup
}

// newFollowers makes followers that do something for a scope. step names it in the telemetry, what in the log.
func newFollowers(step, what string, do func(ctx context.Context, s scope.Scope) error) *followers {
	f := &followers{step: step, what: what, do: do, of: map[scope.Scope]*follower{}}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	return f
}

// follow has a scope looked at soon, and returns at once.
func (f *followers) follow(s scope.Scope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctx.Err() != nil {
		return
	}
	x := f.of[s]
	if x == nil {
		x = &follower{wait: firstRetry}
		f.of[s] = x
	}
	if x.busy {
		x.again = true
		return
	}
	if x.timer != nil {
		x.timer.Stop()
	}
	x.busy = true
	f.done.Go(func() { f.work(s, x) })
}

// work looks at a scope until nothing new came in the meantime.
func (f *followers) work(s scope.Scope, x *follower) {
	for more := true; more; {
		ctx, done := telemetry.Work(f.ctx, "followers", f.step)
		err := f.do(ctx, s)
		done(err)
		if err == nil {
			f.pause()
		}
		f.mu.Lock()
		more = err == nil && x.again
		x.again = false
		switch {
		case more:
		case err == nil || f.ctx.Err() != nil:
			delete(f.of, s)
		default:
			slog.Warn(f.what+", trying again later", "tenant", s.Tenant, "namespace", s.Namespace, "in", x.wait,
				"error", err)
			x.busy = false
			x.timer = time.AfterFunc(x.wait, func() { f.follow(s) })
			x.wait = min(2*x.wait, lastRetry)
		}
		f.mu.Unlock()
	}
}

// pause waits for the rest after a look, or until the work ends. What is asked for in the meantime comes after it.
func (f *followers) pause() {
	if f.rest == 0 {
		return
	}
	select {
	case <-f.ctx.Done():
	case <-time.After(f.rest):
	}
}

// stop ends the work and waits for it.
func (f *followers) stop() {
	f.mu.Lock()
	f.cancel()
	for _, x := range f.of {
		if x.timer != nil {
			x.timer.Stop()
		}
	}
	f.mu.Unlock()
	f.done.Wait()
}

// The gauges of what the knowledge base holds, counted over every scope the database has served.

// factStatuses are the statuses argus.kb.assertions is counted in.
var factStatuses = []string{"committed", "pending", "rejected", "retracted", "superseded"}

// Gauges counts the documents, entities, facts, review items, change sets and rules of every scope and reports the
// sums, and the jobs of the queue. A scope is counted in SQL, without loading its rows.
func (d *Domains) Gauges(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	if err != nil {
		return err
	}
	sums := map[string]int{}
	for _, s := range scopes {
		if err := d.countScope(scope.With(ctx, s), sums); err != nil {
			return err
		}
	}
	for metric, sum := range map[string]int{"argus.kb.documents": sums["documents"],
		"argus.kb.entities": sums["entities"], "argus.kb.review_open": sums["review_open"],
		"argus.kb.changesets_proposed":   sums["changesets_proposed"],
		"argus.kb.changesets_unreviewed": sums["changesets_unreviewed"], "argus.kb.rules": sums["rules"]} {
		telemetry.Gauge(metric, float64(sum), nil)
	}
	for _, st := range factStatuses {
		telemetry.Gauge("argus.kb.assertions", float64(sums["fact:"+st]), map[string]string{"status": st})
	}
	return d.countJobs(ctx)
}

// countJobs reports how many jobs are in each state, and how old the oldest is.
func (d *Domains) countJobs(ctx context.Context) error {
	of, err := d.Jobs.Stats(ctx)
	if err != nil {
		return err
	}
	for _, state := range jobs.States {
		tags := map[string]string{"state": string(state)}
		telemetry.Gauge("argus.jobs.depth", float64(of[state].Depth), tags)
		telemetry.Gauge("argus.jobs.oldest_age_seconds", of[state].OldestAgeSeconds, tags)
	}
	return nil
}

// countScope adds the counts of the context's scope to sums.
func (d *Domains) countScope(ctx context.Context, sums map[string]int) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	n, err := d.Docs.Count(ctx, documents.Query{})
	if err != nil {
		return err
	}
	sums["documents"] += n
	rv, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	type count struct {
		name  string
		st    *store.Store
		table *store.Table
		where expr.Expr
	}
	todo := []count{{"entities", k.Store(), knowledge.Entities, expr.Eq("status", "active")},
		{"review_open", rv.Store(), review.Items, review.InState(review.StateOpen)},
		{"changesets_proposed", reg.St, registry.ChangeSets, expr.Eq("status", "proposed")},
		{"changesets_unreviewed", reg.St, registry.ChangeSets, expr.In("status", "applied", "partially_reviewed")}}
	for _, s := range factStatuses {
		todo = append(todo, count{"fact:" + s, k.Store(), knowledge.Assertions, expr.Eq("status", s)})
	}
	for _, c := range todo {
		n, err := c.st.Count(ctx, c.table, c.where)
		if err != nil {
			return err
		}
		sums[c.name] += n
	}
	rules, err := rv.ActiveRules(ctx, "")
	sums["rules"] += len(rules)
	return err
}

// The knowledge base as an RDF graph, and SPARQL over it at one point in time.

// Graph is kb_graph: committed, asserted facts that hold now, with every entity typed with its class and all its
// ancestors.
func (a *abox) Graph(ctx context.Context, o *registry.Ontology) (*rdf.Graph, error) {
	data, err := a.load(ctx)
	if err != nil {
		return nil, err
	}
	g := registry.Bind(rdf.NewGraph())
	typ, lab := rdf.I(rdf.RDF+"type"), rdf.I(rdf.RDFS+"label")
	for _, id := range data.order {
		e := data.ents[id]
		cid := o.Resolve(store.Str(e, "class_id"))
		if c, ok := o.Get(cid).(*registry.ClassDef); !ok || c == nil {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			g.Add(rdf.I(rdf.RES+id), typ, registry.IRI(c))
		}
		g.Add(rdf.I(rdf.RES+id), lab, rdf.L(store.Str(e, "name")))
	}
	for _, f := range data.facts {
		addFact(ctx, g, o, data, f)
	}
	return g, nil
}

// addFact adds one fact to the instance graph when it is asserted, holds now and names live terms.
func addFact(ctx context.Context, g *rdf.Graph, o *registry.Ontology, data *aboxData, f store.Row) {
	if store.Str(f, "assertion_status") != "asserted" || !store.Holds(ctx, f, "") {
		return
	}
	p := activeProperty(o, store.Str(f, "property_id"))
	sid := store.Str(f, "subject_id")
	if _, ok := data.ents[sid]; p == nil || !ok {
		return
	}
	if p.Kind == "object" {
		if _, ok := data.ents[store.Str(f, "object_id")]; ok {
			g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), rdf.I(rdf.RES+store.Str(f, "object_id")))
		}
		return
	}
	g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), literalOf(p.Range, store.Str(f, "value_norm")))
}

// literalOf types a normalised value by the property's range.
func literalOf(rng, v string) rdf.Term {
	switch rng {
	case "integer":
		if n, err := strconv.Atoi(v); err == nil {
			return rdf.Int(n)
		}
	case "number":
		return rdf.Typed(v, rdf.XSD+"decimal")
	case "date":
		return rdf.Typed(v, rdf.XSD+"date")
	case "boolean":
		return rdf.Typed(v, rdf.XSD+"boolean")
	}
	return rdf.L(v)
}

// queryData loads what a question reads: the facts that hold at the viewed point and, with history, every version of
// every fact as a statement with both of its intervals.
func (d *Domains) queryData(ctx context.Context, history bool) (*rdf.Data, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	kb, err := (&abox{d: d}).Graph(ctx, o)
	if err != nil {
		return nil, err
	}
	if !history {
		return rdf.LoadData(ctx, kb)
	}
	versions := registry.Bind(rdf.NewGraph())
	if _, err := d.factHistory(ctx, versions); err != nil {
		return nil, err
	}
	return rdf.LoadData(ctx, kb, versions)
}

// SPARQL answers one question over the viewed point. With history it also reads every version of every fact.
func (d *Domains) SPARQL(ctx context.Context, query string, history bool) (*rdf.Answer, error) {
	data, err := d.queryData(ctx, history)
	if err != nil {
		return nil, err
	}
	return data.Query(ctx, query)
}

// Core's own jobs, and the worker that runs them.

// JobHandlers are the handlers of core's own jobs by kind: reading a dropped file into the document store, learning
// from a document, copying a namespace, loading a sample, asking a question of an answer test, running a rule, checking
// and writing live documents, reading documents for clusters and keeping pinned clusters and records current, drafting
// taxonomies and filing documents under them, and erasing a namespace or a tenant. Their model calls wait longer for a
// turn than those of a person. A job in a namespace that was deleted since it was filed does nothing.
func (d *Domains) JobHandlers() map[string]jobs.Handler {
	out := map[string]jobs.Handler{ingest.JobKind: d.ReadUpload,
		extraction.JobKind: d.onFreshSearch(d.Extraction.Handle),
		namespaces.JobKind: d.Namespaces.Copy, namespaces.SampleKind: d.Namespaces.Load,
		answertests.JobKind: d.onFreshSearch(d.Tests.Handle), rules.JobKind: d.Rules.Handle, EraseKind: d.eraseTenant,
		livedocs.CheckKind: d.onFreshSearch(d.LiveDocs.Check), livedocs.WriteKind: d.onFreshSearch(d.LiveDocs.Handle),
		clusters.ReadKind: d.Clusters.Read, clusters.FollowKind: d.Clusters.Follow,
		clusters.NameKind: d.Clusters.Name, clusters.LabelKind: d.Clusters.Label,
		records.FollowKind: d.Records.Follow, taxonomies.FollowKind: d.Taxonomies.Follow,
		namespaces.DeleteKind: d.Namespaces.Erase}
	for kind, h := range out {
		out[kind] = func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
			if err := d.Namespaces.Standing(ctx, j.Scope); errors.Is(err, namespaces.ErrGone) {
				slog.InfoContext(ctx, "a job was dropped", "id", j.ID, "kind", j.Kind, "because", err)
				return nil, nil
			} else if err != nil {
				return nil, err
			}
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

// From documents to facts: what the knowledge layer does when the document store changed, and how far the reading of an
// upload got. The document store does not know of it.

// DocumentsChanged is Catch for a caller that cannot do anything about a failure. It is logged: the next change, or
// the next dropped file, catches up.
func (d *Domains) DocumentsChanged(ctx context.Context, s scope.Scope) {
	if d.Extraction == nil || ctx.Value(followLater{}) != nil {
		d.checkers.follow(s)
		return
	}
	if err := d.Catch(ctx, s); err != nil {
		slog.WarnContext(ctx, "following the document store", "scope", s.Key(), "error", err)
	}
}

// manyAtOnce is how many documents may be read in the trace of one request. The reading of more would make a trace that
// nobody can open.
const manyAtOnce = 20

// Catch follows the document store of a scope after it changed, and queues the documents that facts are read from
// without being asked. Live documents are checked too, since they rest on passages as well.
func (d *Domains) Catch(ctx context.Context, s scope.Scope) error {
	d.checkers.follow(s)
	ctx = scope.With(ctx, s)
	waiting, err := d.Extraction.Follow(ctx)
	if ctx.Value(learnHere{}) != nil {
		waiting = nil
	}
	if len(waiting) > manyAtOnce {
		ctx = jobs.Apart(ctx)
	}
	for _, id := range waiting {
		err = errors.Join(err, d.learnFrom(ctx, id, ""))
	}
	return err
}

// followLater marks a context whose caller follows the document store itself.
type followLater struct{}

// FollowLater returns a context in which nobody is told of new documents, because the caller stores many of them and
// follows them once at the end.
func FollowLater(ctx context.Context) context.Context {
	return context.WithValue(ctx, followLater{}, true)
}

// learnHere marks a context whose caller reads the facts itself.
type learnHere struct{}

// LearnHere returns a context in which a new document is not queued for reading, because the caller reads it with
// LearnUpload.
func LearnHere(ctx context.Context) context.Context {
	return context.WithValue(ctx, learnHere{}, true)
}

// LearnUpload reads the facts out of an upload that was just stored, and returns it with what was found.
func (d *Domains) LearnUpload(ctx context.Context, u ingest.UploadView) (UploadView, error) {
	if u.DocID != nil {
		if _, err := d.Extraction.Follow(ctx); err != nil {
			return UploadView{}, err
		}
		if err := d.Extraction.Learn(ctx, *u.DocID); err != nil {
			return UploadView{}, err
		}
	}
	vs, err := d.UploadViews(ctx, []ingest.UploadView{u})
	if err != nil {
		return UploadView{}, err
	}
	return vs[0], nil
}

// learnFrom queues the reading of a document that is still unread. The same text is queued once, which is no error for
// who asks again, and again names a further try for one that was held back or failed.
func (d *Domains) learnFrom(ctx context.Context, docID, again string) error {
	ps, err := d.Extraction.Progress(ctx, []string{docID})
	if err != nil || !ps[docID].Unread() {
		return err
	}
	key := ps[docID].Stamp
	if !ps[docID].Waiting() {
		key += "@" + again
	}
	if _, err = d.Jobs.Enqueue(ctx, scope.Of(ctx), extraction.LearnJob(docID, key)); errors.Is(err, jobs.ErrDuplicate) {
		return nil
	}
	return err
}

// UploadView is an upload with how far the reading of its document got: the two layers as one line of progress.
type UploadView struct {
	ingest.UploadView
	Facts    *int    `json:"facts"`
	Entities *int    `json:"entities"`
	Pending  bool    `json:"pending"`
	Note     *string `json:"note"`
}

// UploadViews adds to uploads what became of their documents.
func (d *Domains) UploadViews(ctx context.Context, ups []ingest.UploadView) ([]UploadView, error) {
	var ids []string
	for _, u := range ups {
		if u.Status == "done" && u.DocID != nil {
			ids = append(ids, *u.DocID)
		}
	}
	ps, err := d.Extraction.Progress(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]UploadView, len(ups))
	for i, u := range ups {
		out[i] = UploadView{UploadView: u}
		if u.Status == "done" && u.DocID != nil {
			out[i].learned(ps[*u.DocID])
		}
	}
	return out, nil
}

// learned carries the progress of the document over to its upload.
func (v *UploadView) learned(p extraction.Progress) {
	switch p.State {
	case "waiting", "reading":
		v.Status, v.Stage, v.FinishedAt = "running", p.Stage, nil
		if v.Stage == "" {
			v.Stage = "reading"
		}
		return
	case "failed":
		why := "The file was stored, but extraction failed: " + p.Error
		v.Status, v.Stage, v.Error = "failed", "failed", &why
		return
	case "held":
		v.Pending = true
	}
	v.Facts, v.Entities = &p.Facts, &p.Entities
	if p.Note != "" {
		v.Note = &p.Note
	}
}

// followEvery is how often another document store is asked what is new, in case it did not say so itself
// (DocumentsChanged). Core's own always does.
const followEvery = 30 * time.Second

// FollowDocuments takes notice of what is new, changed and gone in the document store, in every scope, and queues what
// facts are read from.
func (d *Domains) FollowDocuments(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	for _, s := range scopes {
		d.DocumentsChanged(ctx, s)
	}
	return err
}

// followOther follows a document store other than core's own until ctx ends.
func (d *Domains) followOther(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		if err := d.FollowDocuments(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "following the document store", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Live documents over the other domains: Ask reads the sources and writes the sections, and whatever changes the graph
// or the documents has the live documents checked.

// openLiveDocs opens the live documents over Ask.
func (d *Domains) openLiveDocs(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, livedocs.Schema, livedocs.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, livedocs.Tables...)
	if err != nil {
		return err
	}
	d.LiveDocs = &livedocs.Service{Home: st, Jobs: d.Jobs, Writer: sectionWriter{d}}
	return nil
}

// checkDocuments has the live documents, the pinned clusters, the records and the taxonomies of a scope checked. It
// runs in the background after a save.
func (d *Domains) checkDocuments(ctx context.Context, s scope.Scope) error {
	if d.LiveDocs == nil || d.Clusters == nil || d.Records == nil || d.Taxonomies == nil {
		return nil
	}
	return errors.Join(d.LiveDocs.Changed(ctx, s), d.Clusters.Changed(ctx, s),
		d.Records.Changed(ctx, s), d.Taxonomies.Changed(ctx, s))
}

// onFreshSearch makes a handler of jobs that finds the search up to date with the graph.
func (d *Domains) onFreshSearch(h jobs.Handler) jobs.Handler {
	return func(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
		if err := d.Search.Touch(ctx, j.Scope); err != nil {
			return nil, err
		}
		return h(ctx, j)
	}
}

// sectionWriter writes the sections of live documents through the domain of the Ask screen.
type sectionWriter struct{ d *Domains }

// Write writes a section.
func (w sectionWriter) Write(ctx context.Context, t livedocs.Task) (*livedocs.Draft, error) {
	a, err := w.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	got, err := a.Write(store.Live(ctx), requestOf(t), partOf(t))
	if err != nil {
		return nil, err
	}
	x := &livedocspb.Section{Statements: ask.StatementsOf(got.Statements), Writer: got.Writer, Model: got.Model}
	for _, n := range got.Notes {
		if x.Note != "" {
			x.Note += " "
		}
		x.Note += n
	}
	for _, c := range got.Citations {
		x.Sources = append(x.Sources, sourceOf(c))
	}
	out := &livedocs.Draft{Section: x, Read: marksOf(got.Read), SpendUSD: got.CostUSD}
	if got.Failed != nil {
		out.Failed, out.Passing = got.Failed.Error(), ask.Passing(got.Failed)
	}
	return out, nil
}

// Look reads the sources of a section.
func (w sectionWriter) Look(ctx context.Context, t livedocs.Task) ([]livedocs.Mark, error) {
	a, err := w.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	got, err := a.Look(store.Live(ctx), requestOf(t), partOf(t))
	return marksOf(got), err
}

// Standing returns the cited sources that are still there.
func (w sectionWriter) Standing(ctx context.Context, t livedocs.Task, cited []livedocs.Mark) ([]livedocs.Mark, error) {
	a, err := w.d.Asker(ctx)
	if err != nil {
		return nil, err
	}
	ms := make([]ask.Mark, len(cited))
	for i, m := range cited {
		ms[i] = ask.Mark(m)
	}
	got, err := a.Standing(store.Live(ctx), requestOf(t), ms)
	return marksOf(got), err
}

// requestOf is what a task sets of a question.
func requestOf(t livedocs.Task) ask.Request {
	r := ask.Request{World: t.AsOf, KnownAt: t.KnownAt, Mode: "rules", Models: t.Models, BudgetUSD: t.Budget,
		Options: ask.Included(t.Include)}
	if t.UseModel {
		r.Mode = "model"
	}
	return r
}

// partOf is a task as Ask takes it.
func partOf(t livedocs.Task) ask.Part {
	return ask.Part{Document: t.Document, About: t.About, Title: t.Title, Asks: t.Asks, Others: t.Others,
		Before: t.Before}
}

// marksOf are marks as the live documents keep them.
func marksOf(in []ask.Mark) []livedocs.Mark {
	out := make([]livedocs.Mark, len(in))
	for i, m := range in {
		out[i] = livedocs.Mark(m)
	}
	return out
}

// sourceOf is a citation as a source of a section.
func sourceOf(c ask.Citation) *livedocspb.Source {
	out := &livedocspb.Source{N: int32(c.N), Kind: c.Kind, Id: c.ID, Text: c.Text}
	if f := c.CitedFact; f != nil {
		out.ValidFrom, out.ValidTo, out.Review = string(f.ValidFrom), string(f.ValidTo), f.Review
	}
	for _, q := range c.Evidence {
		out.Quotes = append(out.Quotes, &livedocspb.Quote{Quote: q.Quote, DocId: q.DocID, DocTitle: string(q.DocTitle),
			Start: int32(q.Start), End: int32(q.End)})
	}
	return out
}

// writings are the live documents as a source of answers.
type writings struct{ d *Domains }

// Sections lists the sections that an answer may start from.
func (w writings) Sections(ctx context.Context, knownAt string) ([]ask.WrittenSection, error) {
	docs, err := w.d.LiveDocs.Current(ctx, scope.Of(ctx), knownAt)
	if err != nil {
		return nil, err
	}
	var out []ask.WrittenSection
	for _, d := range docs {
		for _, x := range d.Text.Sections {
			s := ask.WrittenSection{ID: d.Id + "/" + x.Id, Name: d.Definition.Name}
			if x.Title != "" {
				s.Name += ", " + x.Title
			}
			if x.OwnWords != "" {
				s.Own, s.Lines = true, []ask.WrittenLine{{Text: x.OwnWords}}
			}
			for _, l := range x.Statements {
				if len(l.Citations) > 0 {
					s.Lines = append(s.Lines, lineOf(l, x.Sources))
				}
			}
			if len(s.Lines) > 0 {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// hitGroups is Ask's port to groups of what it read, made on the spot by the algorithm that makes topics.
type hitGroups struct{ d *Domains }

// Group goes by what the hits mean, or by their words without an embedding model.
func (g hitGroups) Group(ctx context.Context, hits []ask.Hit, groups int) ([]int, [][]string, error) {
	by, err := clusters.Topics.Build(struct{}{}, kset.Algorithm(ctx, clusters.Topics.Name()), nil)
	if err != nil {
		return nil, nil, err
	}
	texts, vectors := make([]string, len(hits)), make([][]float32, len(hits))
	for i, h := range hits {
		texts[i], vectors[i] = h.Text, h.Vector
	}
	if e, err := g.d.meaning(ctx); err != nil || e == nil {
		vectors = nil
	}
	of, words := clusters.GroupTexts(by, texts, vectors, groups, wordsOfGroup)
	return of, words, nil
}

// wordsOfGroup is how many words tell a group from the others. Ask names it by some of them.
const wordsOfGroup = 12

// themes is Ask's port to the themes of the graph.
type themes struct{ d *Domains }

// at is the knowledge of the call's scope, and its context at a point.
func (t themes) at(ctx context.Context, at bitemporal.Point) (*knowledge.Knowledge, context.Context, error) {
	k, err := t.d.Knowledge.For(ctx, scope.Of(ctx))
	if at != (bitemporal.Point{}) {
		ctx = store.WithView(ctx, at)
	}
	return k, ctx, err
}

// Themes lists themes.
func (t themes) Themes(ctx context.Context, at bitemporal.Point, q knowledge.ThemeQuery) (*knowledge.ThemeList, error) {
	k, ctx, err := t.at(ctx, at)
	if err != nil {
		return nil, err
	}
	return k.ListThemes(ctx, q)
}

// Theme reports on one theme.
func (t themes) Theme(ctx context.Context, at bitemporal.Point, id string) (*knowledge.ThemeReport, error) {
	k, ctx, err := t.at(ctx, at)
	if err != nil {
		return nil, err
	}
	return k.Theme(ctx, id)
}

// Within gives the theme of each entity at a level.
func (t themes) Within(ctx context.Context, at bitemporal.Point, level int, entities []string) (map[string]string,
	error) {
	k, ctx, err := t.at(ctx, at)
	if err != nil {
		return nil, err
	}
	return k.ThemesAt(ctx, level, entities)
}

// readings is Ask's port to how far the reading of the sources got.
type readings struct{ d *Domains }

// Unread counts the documents without facts and the files that did not come in.
func (r readings) Unread(ctx context.Context) (ask.Unread, error) {
	n, err := r.d.Extraction.Unread(ctx)
	if err != nil {
		return ask.Unread{}, err
	}
	in, err := r.d.IngestIn(ctx)
	if err != nil {
		return ask.Unread{}, err
	}
	coming, lost, err := in.Unsettled(ctx)
	return ask.Unread{Waiting: n.Waiting + coming, Never: n.Never, More: n.More, Failed: n.Failed, Lost: lost}, err
}

// lineOf is a statement with the facts it rests on.
func lineOf(l *askv1.Statement, sources []*livedocspb.Source) ask.WrittenLine {
	out := ask.WrittenLine{Text: l.Text}
	for _, s := range sources {
		switch {
		case !slices.Contains(l.Citations, s.N):
		case s.Kind == "fact":
			out.Facts = append(out.Facts, s.Id)
		default:
			out.Other = true
		}
	}
	return out
}

// What changed since an agent last looked: facts, entities, classes and properties, what became of its suggestions, and
// what waits for a person, in one answer. When the agent last looked is kept under its name.

const (
	// newsTool is the tool that says what changed.
	newsTool = "what_changed"
	// lookKey is where the last look of an agent is kept, before its name.
	lookKey = "agent-look:"
	// firstLook is how far back an agent looks that was never here.
	firstLook = 7 * 24 * time.Hour
	// maxAgent is the length of the longest name of an agent.
	maxAgent = 200
	// newsRows is how many versions of a kind are read, newest first, and newsShown how many things of it are listed.
	newsRows, newsShown = 5000, 10
)

// newsOf are the kinds of thing that news are about, each with the name people know it by.
var newsOf = []struct{ kind, name string }{{"assertions", "facts"}, {"entities", "entities"}, {"class", "classes"},
	{"property", "properties"}}

// over are the states of a fact, entity, class or property that no longer counts.
var over = []string{"superseded", "retracted", "rejected", "deprecated", "merged", "deleted"}

// News is what changed from one instant to another.
type News struct {
	Since       string           `json:"since"`
	Until       string           `json:"until"`
	Note        string           `json:"note,omitempty"`
	Changed     map[string]*Kind `json:"changed"`
	Suggestions []map[string]any `json:"your_suggestions,omitempty"`
	Waiting     map[string]int   `json:"waiting_for_a_person"`
}

// Kind is what changed among the things of one kind. Each thing counts once, by where it ended up.
type Kind struct {
	New     int    `json:"new"`
	Changed int    `json:"changed"`
	Ended   int    `json:"ended"`
	More    bool   `json:"there_is_more,omitempty"`
	Latest  []Item `json:"latest"`
}

// Item is one thing that changed.
type Item struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	How   string `json:"how"`
	When  string `json:"when"`
	By    string `json:"by,omitempty"`
}

// agentKey is the context key of the name an agent signed in with.
type agentKey struct{}

// WithAgent is a context that knows under which name an agent signed in, empty when it did not.
func WithAgent(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, agentKey{}, name)
}

// newsArgs are the arguments of what_changed that ask for news.
type newsArgs struct {
	Agent string `json:"agent"`
	Since string `json:"since"`
}

// asksForNews tells whether a call of what_changed names no window, so that it is about the last look.
func asksForNews(raw []byte) (newsArgs, bool) {
	in := struct {
		newsArgs
		TxFrom string `json:"tx_from"`
		TxTo   string `json:"tx_to"`
	}{}
	if len(raw) > 0 && json.Unmarshal(raw, &in) != nil {
		return newsArgs{}, false
	}
	return in.newsArgs, in.TxFrom == "" && in.TxTo == ""
}

// news answers what_changed without a window. An agent with a name starts where it left off, unless it says since when.
func (d *Domains) news(ctx context.Context, in newsArgs) (any, error) {
	ctx = store.Live(ctx)
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	name := in.Agent
	if s, _ := ctx.Value(agentKey{}).(string); s != "" {
		name = s
	}
	name = strings.TrimSpace(name)
	if len(name) > maxAgent {
		return map[string]any{"error": "keep your name short, the same one each time"}, nil
	}
	n := &News{Changed: map[string]*Kind{}, Waiting: map[string]int{}}
	if n.Since, err = bitemporal.NormTime(in.Since); err != nil {
		return map[string]any{"error": "since must be an ISO-8601 date or instant, such as 2026-03-31T09:00:00Z"}, nil
	}
	if n.Since == "" {
		if n.Since, n.Note, err = lastLook(ctx, r.Store(), name); err != nil {
			return nil, err
		}
	}
	settled, err := d.settle(ctx, n)
	if err != nil {
		return nil, err
	}
	if err := d.fill(ctx, n, r, name); err != nil {
		return nil, err
	}
	if name != "" && settled && in.Since == "" {
		err = r.Store().KVSet(ctx, lookKey+name, n.Until)
	}
	return n, err
}

// lastLook is when an agent last looked, and a note when argus does not know.
func lastLook(ctx context.Context, st *store.Store, name string) (string, string, error) {
	first, err := bitemporal.NormTime(time.Now().UTC().Add(-firstLook).Format(time.RFC3339))
	if err != nil {
		return "", "", err
	}
	if name == "" {
		return first, "Give your name as agent, the same one each time, to start from your last look. These are the " +
			"last seven days.", nil
	}
	v, err := st.KVGet(ctx, lookKey+name, nil)
	if s, _ := v.(string); s != "" || err != nil {
		return s, "", err
	}
	return first, "This is your first look, so these are the last seven days.", nil
}

// settle sets the end of the news, once no write from before it is under way. When one takes too long the answer is
// what there is, and the look does not count: the next one starts at the same place.
func (d *Domains) settle(ctx context.Context, n *News) (bool, error) {
	n.Until = store.Now()
	settled := true
	for _, st := range []*store.Store{d.RegStore, d.Knowledge.Store(), d.Review.Store()} {
		b, err := st.For(ctx, scope.Of(ctx))
		if err != nil {
			return false, err
		}
		ok, err := (&store.Patience{}).Settled(ctx, b, func(context.Context) error { return nil })
		if err != nil {
			return false, err
		}
		settled = settled && ok
	}
	return settled, nil
}

// fill reads the news.
func (d *Domains) fill(ctx context.Context, n *News, r *review.Review, name string) error {
	a, err := d.Asker(ctx)
	if err != nil {
		return err
	}
	label, err := a.Labeller(ctx, nil)
	if err != nil {
		return err
	}
	for _, k := range newsOf {
		st := d.Knowledge.Store()
		if k.kind == "class" || k.kind == "property" {
			st = d.RegStore
		}
		if st, err = st.For(ctx, scope.Of(ctx)); err != nil {
			return err
		}
		if n.Changed[k.name], err = kindNews(ctx, st, k.kind, n, label); err != nil {
			return err
		}
	}
	return errors.Join(suggested(ctx, r.Store(), n, name), waiting(ctx, r.Store(), n))
}

// kindNews reads what changed among the things of one kind: versions that began, and things whose last version ended.
func kindNews(ctx context.Context, st *store.Store, kind string, n *News,
	label func(kind string, data map[string]any) string) (*Kind, error) {
	out := &Kind{Latest: []Item{}}
	within := func(col string) expr.Expr {
		return expr.And(expr.Eq("kind", kind), expr.Ge(col, n.Since), expr.Lt(col, n.Until))
	}
	began, err := st.RawRows(ctx, store.Versions, store.Query{Where: within("tx_from"), Limit: newsRows,
		Order: []expr.Order{expr.Desc("tx_from"), expr.Desc("vid")}})
	if err != nil {
		return nil, err
	}
	ended, err := st.RawRows(ctx, store.Versions, store.Query{Where: within("tx_to"), Limit: newsRows,
		Order: []expr.Order{expr.Desc("tx_to"), expr.Desc("vid")}})
	if err != nil {
		return nil, err
	}
	out.More = len(began) == newsRows || len(ended) == newsRows
	open, err := openIDs(ctx, st, kind, ended)
	if err != nil {
		return nil, err
	}
	items, latest := itemsOf(slices.Concat(began, ended), n, open)
	for _, it := range items {
		out.count(it.How)
		if len(out.Latest) < newsShown {
			it.Label = label(kind, store.Map(latest[it.ID], "data"))
			out.Latest = append(out.Latest, *it)
		}
	}
	return out, nil
}

// itemsOf makes one item of all versions of a thing, newest first, and returns the newest version of each.
func itemsOf(vs []store.Row, n *News, open map[string]bool) ([]*Item, map[string]store.Row) {
	things, latest := map[string]*Item{}, map[string]store.Row{}
	var out []*Item
	for _, v := range vs {
		id := store.Str(v, "id")
		it := things[id]
		if it == nil {
			it = itemOf(v, open[id])
			things[id], latest[id] = it, v
			out = append(out, it)
		}
		if it.How == "changed" && !basic.Present(v["prev_vid"]) && inWindow(v, n) {
			it.How = "new"
		}
	}
	slices.SortStableFunc(out, func(a, b *Item) int { return strings.Compare(b.When, a.When) })
	return out, latest
}

// itemOf is a thing by its newest version. One without an open version is gone.
func itemOf(v store.Row, open bool) *Item {
	it := &Item{ID: store.Str(v, "id"), How: "changed", When: store.Str(v, "tx_from"), By: store.Str(v, "author")}
	if slices.Contains(over, store.Str(store.Map(v, "data"), "status")) {
		it.How = "ended"
	}
	if to := store.Str(v, "tx_to"); to != "" && !open {
		it.How, it.When, it.By = "ended", to, ""
	}
	return it
}

// inWindow tells whether a version began within the news.
func inWindow(v store.Row, n *News) bool {
	from := store.Str(v, "tx_from")
	return from >= n.Since && from < n.Until
}

// count adds one thing.
func (k *Kind) count(how string) {
	switch how {
	case "new":
		k.New++
	case "ended":
		k.Ended++
	default:
		k.Changed++
	}
}

// openIDs are the things of some versions that still have an open one.
func openIDs(ctx context.Context, st *store.Store, kind string, vs []store.Row) (map[string]bool, error) {
	out := map[string]bool{}
	var ids []string
	for _, v := range vs {
		ids = append(ids, store.Str(v, "id"))
	}
	slices.Sort(ids)
	for part := range slices.Chunk(slices.Compact(ids), 500) {
		rows, err := st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Eq("kind", kind),
			expr.IsNull("tx_to"), expr.In("id", part...))})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[store.Str(r, "id")] = true
		}
	}
	return out, nil
}

// suggested adds what people decided about the suggestions of the agent.
func suggested(ctx context.Context, st *store.Store, n *News, name string) error {
	if name == "" {
		return nil
	}
	rows, err := st.Rows(ctx, review.Suggestions, store.Query{Where: expr.And(expr.Eq("agent", name),
		expr.Ge("decided_at", n.Since), expr.Lt("decided_at", n.Until)), Order: []expr.Order{expr.Desc("decided_at")},
		Limit: 2 * newsShown})
	for _, s := range rows {
		n.Suggestions = append(n.Suggestions, map[string]any{"id": s["id"], "kind": s["kind"], "status": s["status"],
			"note": s["note"], "fact_id": s["fact_id"], "result_id": s["result_id"]})
	}
	return err
}

// waiting counts what waits for a person.
func waiting(ctx context.Context, st *store.Store, n *News) error {
	for name, t := range map[string]*store.Table{"review_items": review.Items, "suggestions": review.Suggestions,
		"proposals": review.Proposals} {
		c, err := st.Count(ctx, t, review.InState(review.StateOpen))
		if err != nil {
			return err
		}
		n.Waiting[name] = c
	}
	return nil
}

// The schemas of every domain with the files that make their tables, for upgrades of the whole database.

// Fits fails with db.ErrNewer when a newer argus changed the database in a way that this one cannot work with, in any
// of its schemas.
func (d *Domains) Fits(ctx context.Context) error {
	if c, ok := d.searchDB.(db.Comparer); ok {
		return c.Fits(ctx, Parts())
	}
	return nil
}

// Parts lists every schema that core works in.
func Parts() []db.Part {
	return []db.Part{
		{Schema: jobs.Schema, Files: []fs.FS{jobs.Migrations()}},
		{Schema: namespaces.SettingsSchema, Files: namespaces.SettingsMigrations()},
		{Schema: registry.Schema, Files: registry.Migrations()},
		{Schema: "ingest", Files: ingest.Migrations()},
		{Schema: "knowledge", Files: knowledge.Migrations()},
		{Schema: "extraction", Files: extraction.Migrations()},
		{Schema: llmgateway.Schema, Files: llmgateway.Migrations()},
		{Schema: review.DBSchema, Files: review.Migrations()},
		{Schema: search.DBSchema, Files: search.Migrations()},
		{Schema: alerts.Schema, Files: alerts.Migrations()},
		{Schema: reasoner.Schema, Files: reasoner.Migrations()},
		{Schema: rules.Schema, Files: rules.Migrations()},
		{Schema: answertests.Schema, Files: answertests.Migrations()},
		{Schema: livedocs.Schema, Files: livedocs.Migrations()},
		{Schema: clusters.Schema, Files: clusters.Migrations()},
		{Schema: records.Schema, Files: records.Migrations()},
		{Schema: taxonomies.Schema, Files: taxonomies.Migrations()},
		{Schema: peoplestore.Schema, Files: []fs.FS{peoplestore.Migrations()}},
	}
}

// The in-process ports between domains that no domain package provides itself: what the knowledge layer does
// when the document store changes, search's Registry over the registry, and alerts' Team over the review domain. Each
// binds to the scope the context carries.

// KnowledgeIn is the knowledge domain bound to the context's scope.
func (d *Domains) KnowledgeIn(ctx context.Context) (*knowledge.Knowledge, error) {
	return d.Knowledge.For(ctx, scope.Of(ctx))
}

// ReviewIn is the review domain bound to the context's scope.
func (d *Domains) ReviewIn(ctx context.Context) (*review.Review, error) {
	return d.Review.For(ctx, scope.Of(ctx))
}

// IngestIn is the ingest domain bound to the context's scope.
func (d *Domains) IngestIn(ctx context.Context) (*ingest.Ingest, error) {
	return d.Ingest.For(ctx, scope.Of(ctx))
}

// RegistryIn is the registry store bound to the context's scope.
func (d *Domains) RegistryIn(ctx context.Context) (*registry.Store, error) {
	st, err := d.RegStore.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	return registry.NewStore(st), nil
}

// Asker binds Ask to the context's scope.
func (d *Domains) Asker(ctx context.Context) (*ask.Asker, error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	return &ask.Asker{B: b, Gen: d.Gen, Loop: d.loop(), Infer: logic{d: d}, Docs: writings{d}, Reads: readings{d},
		Groups: hitGroups{d}, Themes: themes{d}}, nil
}

// loop runs models that work with tools, nil when there is no gateway to ask.
func (d *Domains) loop() agentloop.Runner {
	if d.Gen == nil {
		return nil
	}
	return agentloop.Loop{Gen: d.Gen}
}

// logic is Ask's port to what follows by logic, over the reasoner.
type logic struct {
	d *Domains
}

// Inferred lists what follows about an entity at a point.
func (l logic) Inferred(ctx context.Context, entityID string, at bitemporal.Point, limit int) ([]ask.Inference, error) {
	p, err := reasoner.PointOf(at.ValidAt, at.TxAt)
	if err != nil {
		return nil, err
	}
	got, err := l.d.Reasoner.Derived(ctx, scope.Of(ctx), entityID, p, limit)
	if errors.Is(err, reasoner.ErrTooMuch) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]ask.Inference, len(got))
	for i, x := range got {
		out[i] = ask.Inference{ID: x.Subject + " " + x.Relation + " " + x.Object, Text: x.Text, Reason: x.Reason,
			FactIDs: x.FactIDs}
	}
	return out, nil
}

// graph is the reasoner's port to the entities and the facts between them.
type graph struct {
	d *Domains
}

// at binds the knowledge domain to a scope, and a context to a point in time.
func (g graph) at(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) (*knowledge.Knowledge, context.Context,
	error) {
	k, err := g.d.Knowledge.For(ctx, sc)
	return k, store.WithView(ctx, registry.Point(at)), err
}

// thing is an entity as the reasoner reads it.
func thing(e store.Row) reasoner.Thing {
	return reasoner.Thing{ID: store.Str(e, "id"), Name: store.Str(e, "name"), Class: store.Str(e, "class_id"),
		Aliases: store.Strings(e, "aliases")}
}

// Things is the entity with an id, else those whose name or alias contains the text.
func (g graph) Things(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint, name string) ([]reasoner.Thing,
	error) {
	k, ctx, err := g.at(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	e, err := k.Entity(ctx, name)
	if err != nil {
		return nil, err
	}
	if e != nil {
		return []reasoner.Thing{thing(e)}, nil
	}
	rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Ne("status", "merged")})
	if err != nil {
		return nil, err
	}
	var out []reasoner.Thing
	for _, r := range rows {
		x := thing(r)
		if slices.ContainsFunc(append([]string{x.Name}, x.Aliases...), func(s string) bool {
			return strings.Contains(strings.ToLower(s), strings.ToLower(strings.TrimSpace(name)))
		}) {
			out = append(out, x)
		}
	}
	return out, nil
}

// Around are the entities around one and the facts between them.
func (g graph) Around(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint, id string, depth, limit int) (
	[]reasoner.Thing, []reasoner.Link, error) {
	k, ctx, err := g.at(ctx, sc, at)
	if err != nil {
		return nil, nil, err
	}
	rows, edges, err := k.Neighbours(ctx, id, knowledge.Follow{}, depth, limit)
	things, links := make([]reasoner.Thing, len(rows)), make([]reasoner.Link, len(edges))
	for i, r := range rows {
		things[i] = thing(r)
	}
	for i, e := range edges {
		links[i] = reasoner.Link{ID: e.FactID, From: e.From, Property: e.PropertyID, To: e.To, Status: e.Status}
	}
	return things, links, err
}

// sourceText is review's Sources port over the document store.
type sourceText struct {
	d *Domains
}

var _ review.Sources = sourceText{}

// Source reads one document's text.
func (x sourceText) Source(ctx context.Context, id string) (review.Source, error) {
	doc, err := x.d.Docs.Get(ctx, id)
	if errors.Is(err, documents.ErrNotFound) {
		return review.Source{}, fmt.Errorf("%w: %s", fault.ErrNotFound, id)
	}
	if err != nil {
		return review.Source{}, err
	}
	if doc.Body == "" {
		return review.Source{}, review.ErrNoText
	}
	return review.Source{Title: doc.Title, Body: doc.Body, Revision: doc.Revision,
		About: knowledge.AboutDocument(doc)}, nil
}

// searchRegistry is search's Registry port over the registry store.
type searchRegistry struct {
	St *store.Store
}

// Schema reads the latest ontology of the context's scope as search reads it.
func (s searchRegistry) Schema(ctx context.Context) (*search.Schema, error) {
	st, err := s.St.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	o, err := registry.NewStore(st).Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	return SchemaOf(o), nil
}

// SchemaOf converts a registry ontology to search's schema.
func SchemaOf(o *registry.Ontology) *search.Schema {
	return search.NewSchema(o.VersionString(), knowledge.ClassList(o), knowledge.OntologyView{O: o}.Properties())
}

// The prompts of all domains for the settings, which show people what a model is sent.

// promptOf is the prompt of a step from the domain that does it.
func (d *Domains) promptOf(ctx context.Context, step string) (guidance.Prompt, error) {
	for _, of := range []func(context.Context, string) guidance.Prompt{ask.StepPrompt, knowledge.StepPrompt} {
		if p := of(ctx, step); p.System != "" {
			return p, nil
		}
	}
	return d.Extraction.Prompt(ctx, step)
}

// Records over the other domains: their documents come from the document store, and what their fields say is written to
// the graph under classes and properties of the ontology.

// recordAuthor writes the facts of records.
const recordAuthor = "argus"

// openRecords opens the records over the documents and the graph.
func (d *Domains) openRecords(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, records.Schema, records.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, records.Tables...)
	if err != nil {
		return err
	}
	d.Records = &records.Service{Home: st, Jobs: d.Jobs, Docs: d.Docs, Graph: recordGraph{d}}
	return nil
}

// recordGraph is the graph as the records write to it.
type recordGraph struct{ d *Domains }

// Waits tells whether nothing goes to the graph unasked in the context's scope.
func (recordGraph) Waits(ctx context.Context) bool {
	s := kset.Effective(ctx)
	return s.GetExtraction().GetReadNew() == "none" || s.GetReview().GetMode() == "gated"
}

// Called maps ids of the ontology to labels.
func (g recordGraph) Called(ctx context.Context, ids []string) (map[string]string, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, id := range ids {
		switch e := o.Get(o.Resolve(id)).(type) {
		case *registry.ClassDef:
			out[id] = e.Label
		case *registry.PropertyDef:
			out[id] = e.Label
		}
	}
	return out, nil
}

// wording gives the rules of a kind their places in the ontology.
type wording struct {
	g    recordGraph
	o    *registry.Ontology
	kind string
	by   string
	why  string
}

// Words finds the classes and properties of a kind, and adds what is missing.
func (g recordGraph) Words(ctx context.Context, s records.Spec) (records.Spec, error) {
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return s, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return s, err
	}
	w := &wording{g: g, o: o, kind: "human", by: s.Author.GetId(), why: "for the records of the kind " + s.Name}
	if s.Author.GetKind() == commonv1.AuthorKind_AUTHOR_KIND_AGENT {
		w.kind = access.Agent
	}
	s.Class, s.Out, err = w.class(ctx, s.Class, s.Name, "Records with about the same fields, one entity for each")
	if err != nil || s.Out {
		return s, err
	}
	of := map[string]records.Rule{"": {Class: s.Class}}
	for _, r := range inOrder(s.Rules) {
		if r.Fact() {
			err = w.fact(ctx, r, of[cmp.Or(r.About, r.In)])
		} else {
			err = w.thing(ctx, s, r, of[r.In])
			of[r.Field] = *r
		}
		if err != nil {
			return s, err
		}
	}
	return s, nil
}

// inOrder are the rules with those that others need before them: the lists from the outside in, then the things, then
// the facts.
func inOrder(rules []records.Rule) []*records.Rule {
	out := make([]*records.Rule, len(rules))
	for i := range rules {
		out[i] = &rules[i]
	}
	rank := func(r *records.Rule) int {
		switch {
		case r.Item():
			return len(r.Field) - math.MaxInt32
		case r.Thing():
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b *records.Rule) int { return cmp.Compare(rank(a), rank(b)) })
	return out
}

// class finds or adds a class. It is out when it was known and is no longer in the ontology.
func (w *wording) class(ctx context.Context, id, name, means string) (string, bool, error) {
	if id != "" {
		c, ok := w.o.Get(w.o.Resolve(id)).(*registry.ClassDef)
		if !ok || c.Status != "accepted" {
			return id, true, nil
		}
		return c.ID, false, nil
	}
	find := func() string {
		for _, c := range w.o.ActiveClasses() {
			if strings.EqualFold(c.Label, name) {
				return c.ID
			}
		}
		return ""
	}
	if id := find(); id != "" {
		return id, false, nil
	}
	err := w.edit(ctx, registry.Op{"op": "add_class", "label": name, "definition": means})
	return find(), false, err
}

// property finds or adds a property. A known one that no longer fits its class, because the rule names another class
// now, is looked for anew.
func (w *wording) property(ctx context.Context, id string, op registry.Op) (string, bool, error) {
	kind, domain := store.Str(op, "kind"), store.Str(op, "domain")
	fits := func(p *registry.PropertyDef) bool {
		return w.o.IsA(domain, p.Domain) && (kind == "data" || w.o.IsA(store.Str(op, "range"), p.Range))
	}
	if id != "" {
		p, ok := w.o.Get(w.o.Resolve(id)).(*registry.PropertyDef)
		if !ok || p.Status != "accepted" {
			return id, true, nil
		}
		if fits(p) {
			return p.ID, false, nil
		}
	}
	label := store.Str(op, "label")
	find := func() string {
		for _, p := range w.o.ActiveProperties(kind) {
			if strings.EqualFold(p.Label, label) && fits(p) {
				return p.ID
			}
		}
		return ""
	}
	if id := find(); id != "" {
		return id, false, nil
	}
	if c, ok := w.o.Get(store.Str(op, "range")).(*registry.ClassDef); ok && w.leads(label, domain) {
		label += " " + strings.ToLower(c.Label)
		op["label"] = label
		if id := find(); id != "" {
			return id, false, nil
		}
	}
	err := w.edit(ctx, op)
	return find(), false, err
}

// leads tells whether a class has a link with a name, which then leads to things of another class than the one wanted.
func (w *wording) leads(label, domain string) bool {
	return slices.ContainsFunc(w.o.ActiveProperties("object"), func(p *registry.PropertyDef) bool {
		return p.Domain == domain && strings.EqualFold(p.Label, label)
	})
}

// thing finds the class of a thing or of the items of a list, and the property that links it to the record or to the
// item that it belongs to. What belongs to an item that people took out is out too.
func (w *wording) thing(ctx context.Context, s records.Spec, r *records.Rule, of records.Rule) error {
	if r.Out = of.Out; r.Out {
		return nil
	}
	var err error
	r.Class, r.Out, err = w.class(ctx, r.Class, r.Name, "Named in the field "+r.Field+" of "+s.Name)
	if err != nil || r.Out {
		return err
	}
	r.Property, r.Out, err = w.property(ctx, r.Property, registry.Op{"op": "add_property", "kind": "object",
		"label": r.Link, "definition": "The field " + r.Field + " of the record", "domain": of.Class,
		"range": r.Class, "cardinality": oneOrMany(r)})
	return err
}

// fact finds the property of a fact about the record, about one of its things or about one of its items.
func (w *wording) fact(ctx context.Context, r *records.Rule, about records.Rule) error {
	if r.Out = about.Out; r.Out {
		return nil
	}
	var err error
	r.Property, r.Out, err = w.property(ctx, r.Property, registry.Op{"op": "add_property", "kind": "data",
		"label": r.Name, "definition": "The field " + r.Field + " of the record", "domain": about.Class,
		"range": r.Range, "cardinality": oneOrMany(r)})
	return err
}

// oneOrMany is how many values a field has in one record, or in one item when it belongs to that.
func oneOrMany(r *records.Rule) string {
	if strings.Contains(strings.TrimPrefix(r.Field, r.In), "[]") {
		return "many"
	}
	return "one"
}

// edit changes the ontology on behalf of whoever set the kind up, and reads it again.
func (w *wording) edit(ctx context.Context, op registry.Op) error {
	r, err := w.g.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	got, err := r.Edit(ctx, []registry.Op{op}, w.kind, w.by, w.why)
	if err != nil {
		return err
	}
	if len(got.Failed) > 0 {
		return fault.Invalid("The ontology does not take %s: %s", store.Str(op, "label"), got.Failed[0].Error)
	}
	reg, err := w.g.d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	w.o, err = reg.Ontology(ctx, "")
	return err
}

// Write brings the graph in line with a record.
func (g recordGraph) Write(ctx context.Context, e records.Entry) (string, json.RawMessage, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", nil, err
	}
	in := knowledge.RecordIn{DocID: e.Doc.ID, Older: e.Older, SourceRef: e.Doc.SourceRef, Kind: e.Kind,
		ClassID: e.Class, Names: e.Names, At: valueSpan(e.Doc, e.At), From: e.Doc.Start(), Changed: e.Changed,
		Claimed: e.Claimed}
	if len(e.Wrote) > 0 {
		if err := json.Unmarshal(e.Wrote, &in.Before); err != nil {
			return "", nil, err
		}
	}
	if e.Doc.Period.Set() {
		in.Source = &e.Doc
	}
	for i, t := range e.Things {
		in.Things = append(in.Things, thingIn(e.Doc, t))
		in.Facts = append(in.Facts, knowledge.RecordFact{PropertyID: t.Rule.Property, Subject: t.In, Object: i,
			At: lineSpan(e.Doc, t.Line)})
	}
	for _, f := range e.Facts {
		in.Facts = append(in.Facts, knowledge.RecordFact{PropertyID: f.Rule.Property, Subject: f.About,
			Object: knowledge.Itself, Value: f.Line.Value, At: lineSpan(e.Doc, f.Line)})
	}
	out, err := k.WriteRecord(ctx, in, recordAuthor)
	if err != nil || out.Entity == "" {
		return "", nil, err
	}
	raw, err := json.Marshal(out)
	return out.Entity, raw, err
}

// thingIn is a thing of a record, or an item of one of its lists, as the graph takes it.
func thingIn(d documents.Document, t records.Named) knowledge.RecordThing {
	out := knowledge.RecordThing{ClassID: t.Rule.Class, Name: t.Line.Value, At: valueSpan(d, t.Line), Entity: t.Entity,
		Self: t.Self}
	if t.Rule.Item() {
		out.Name, out.At, out.Item, out.In = t.Label, lineSpan(d, t.Line), t.Key, t.In
	}
	return out
}

// lineSpan is a line of a record as evidence.
func lineSpan(d documents.Document, l records.Line) knowledge.Span {
	return knowledge.Span{DocID: d.ID, Start: l.Start, End: l.End, Quote: l.Quote}
}

// valueSpan is the value of a line as evidence.
func valueSpan(d documents.Document, l records.Line) knowledge.Span {
	quote := []rune(l.Quote)
	return knowledge.Span{DocID: d.ID, Start: l.ValueAt, End: l.ValueEnd,
		Quote: string(quote[l.ValueAt-l.Start : l.ValueEnd-l.Start])}
}

// The rules service in one process with the knowledge domain: the graph as rules.Graph, the actions with what they
// need from the other domains, and the call after a save that started rules.

// followFor is how long one look at the matches of a scope may take. What it leaves is taken a little later.
const followFor = 2 * time.Minute

// rulesGraph is the knowledge domain of one scope as the rules service sees it.
type rulesGraph struct {
	k *knowledge.Knowledge
}

var _ rules.Graph = rulesGraph{}

// Vocabulary gives the classes and properties.
func (g rulesGraph) Vocabulary(ctx context.Context) (flow.Vocabulary, error) {
	return g.k.Vocabulary(ctx)
}

// Publish hands the rules to the saves.
func (g rulesGraph) Publish(ctx context.Context, defs []flow.Def) error {
	return g.k.PublishRules(ctx, defs)
}

// Matches lists the matches that were not taken yet.
func (g rulesGraph) Matches(ctx context.Context, limit int) ([]rules.Match, error) {
	ms, err := g.k.Matches(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]rules.Match, len(ms))
	for i, m := range ms {
		b, err := json.Marshal(m.Change)
		if err != nil {
			return nil, err
		}
		out[i] = rules.Match{ID: m.ID, Rule: m.Rule, Version: m.Version, Change: b, Data: m.Data, Due: m.Due,
			Holds: m.Holds}
	}
	return out, nil
}

// Take forgets a match.
func (g rulesGraph) Take(ctx context.Context, id string) error {
	return g.k.TakeMatch(ctx, id)
}

// Stands tells whether a change is still how things are.
func (g rulesGraph) Stands(ctx context.Context, change json.RawMessage) (bool, error) {
	var c knowledge.Change
	if err := json.Unmarshal(change, &c); err != nil {
		return false, err
	}
	return g.k.Stands(ctx, c)
}

// Past lists the last changes.
func (g rulesGraph) Past(ctx context.Context, entity string, limit int) ([]rules.Event, error) {
	ps, err := g.k.Past(ctx, entity, limit)
	if err != nil {
		return nil, err
	}
	out := make([]rules.Event, len(ps))
	for i, p := range ps {
		out[i] = rules.Event{At: p.Change.Due, Data: p.Data}
	}
	return out, nil
}

// WouldStart counts what already holds.
func (g rulesGraph) WouldStart(ctx context.Context, def flow.Def) (int, error) {
	return g.k.WouldStart(ctx, def)
}

// StartNow matches what already holds.
func (g rulesGraph) StartNow(ctx context.Context, def flow.Def, limit int) (int, error) {
	return g.k.StartNow(ctx, def, limit)
}

// Facts are the facts of a thing.
func (g rulesGraph) Facts(ctx context.Context, entity string) (map[string]any, error) {
	return g.k.Known(ctx, entity)
}

// Incoming lists what points to a thing.
func (g rulesGraph) Incoming(ctx context.Context, entity, property string) ([]any, error) {
	return g.k.Pointing(ctx, entity, property)
}

// ruleActions are the actions that come with Argus, inside the operator's limits.
func (d *Domains) ruleActions(cs rules.Connections, limits config.Automations) rules.Source {
	m := rules.Models{Gen: d.Gen, Budget: cmp.Or(limits.BudgetUSD, 0.5)}
	client := rules.Client(limits.PrivateHosts)
	reads := rules.Reads(func(ctx context.Context) (rules.Facts, error) {
		k, err := d.KnowledgeIn(ctx)
		return rulesGraph{k}, err
	})
	return rules.JoinActions(rules.Log(slog.Default()), rules.Webhook(cs, client),
		rules.Slack(cs, client, rules.SlackURL), rules.AskModel(m), rules.Investigate(m, agentTools{d}), reads,
		rules.MCP(cs, client))
}

// keyFile is the file of the key for secrets. A database in memory needs none, because its secrets end with it.
func keyFile(o Options) string {
	if o.Config.SecretsKeyFile == "" && strings.HasPrefix(o.URL, "memory:") {
		return ""
	}
	return cmp.Or(o.Config.SecretsKeyFile, config.KeyFile)
}

// openRules opens the rules service.
func (d *Domains) openRules(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, rules.Schema, rules.Migrations())
	if err != nil {
		return err
	}
	d.Rules, err = rules.Open(ctx, x, scope.Default, rules.Options{Jobs: d.Jobs,
		Actions: func(cs rules.Connections) rules.Source {
			return d.ruleActions(cs, o.Config.Automations)
		},
		KeyFile: keyFile(o), PrivateHosts: o.Config.Automations.PrivateHosts,
		Secrets: o.Secrets, Graphs: func(ctx context.Context, s scope.Scope) (rules.Graph, error) {
			k, err := d.Knowledge.For(ctx, s)
			return rulesGraph{k}, err
		}})
	if err != nil {
		return err
	}
	d.LLM.KeepKeys(d.Rules.Secrets())
	return nil
}

// followRules takes the matches of a scope and makes the runs. It runs in the background after a save.
func (d *Domains) followRules(ctx context.Context, s scope.Scope) error {
	if d.Rules == nil {
		return nil
	}
	ctx, stop := context.WithTimeout(ctx, followFor)
	defer stop()
	r, err := d.Rules.For(ctx, s)
	if err != nil {
		return err
	}
	_, err = r.Follow(ctx)
	return err
}

// ResumeRules takes the matches that a process left behind when it stopped, in every scope that has rules. A
// scope that fails does not hold up the others.
func (d *Domains) ResumeRules(ctx context.Context) error {
	scopes, err := d.Search.Scopes(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, s := range scopes {
		r, err := d.Rules.For(ctx, s)
		if err == nil {
			err = r.Resume(ctx)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s/%s: %w", s.Tenant, s.Namespace, err))
		}
	}
	return errors.Join(failed...)
}

// The samples in the program: what loads one, and who gets the first one without asking.

// openSamples opens what fills a namespace with a sample, which goes through every other domain.
func (d *Domains) openSamples(_ context.Context, o Options) error {
	load := (&SampleLoader{Settings: d.Settings, Registry: d.RegStore, Ingest: d.Ingest,
		Knowledge: d.Knowledge, Extraction: d.Extraction, Alerts: d.Alerts, Docs: d.Docs,
		Review: d.Review, Access: d.Access, Records: d.Records, Clusters: d.Clusters, Taxonomies: d.Taxonomies,
		LiveDocs: d.LiveDocs, Reasoner: d.Reasoner, Rules: d.Rules, Tests: d.Tests}).Load
	if !o.Config.NoSample {
		d.Access.Opened = d.greet
	}
	d.Namespaces.Fill = func(ctx context.Context, sc scope.Scope, id, by string) error {
		return load(LearnHere(ctx), sc, id, by)
	}
	return nil
}

// Welcome loads the first sample for a tenant that nobody used yet, beside its empty default namespace. by is who will
// find the alerts of the sample. It tells whether it did, which is once per tenant at most.
func (d *Domains) Welcome(ctx context.Context, tenant, by string) (bool, error) {
	s := Samples()[0]
	return d.Namespaces.Welcome(ctx, tenant, s.ID, s.Edition, s.Title, by)
}

// greet is Welcome for a workspace that somebody just made. The workspace is there without a sample too, so a failure
// is only logged.
func (d *Domains) greet(ctx context.Context, tenant, by string) {
	if _, err := d.Welcome(ctx, tenant, by); err != nil {
		slog.WarnContext(ctx, "a new workspace has no sample", "error", err)
	}
}

// Changes to the ontology with what hangs on it. A merge, a split or a deprecation moves entities and facts, and taking
// one back moves them again. All of it is kept, or nothing.

// schemaEdits is how the registry's service changes the ontology.
type schemaEdits struct {
	d *Domains
}

var _ registry.Edits = schemaEdits{}

// Change applies ops as one change set, through the review domain.
func (s schemaEdits) Change(ctx context.Context, ops []registry.Op, authorKind, author, rationale string) (
	*registry.Result, error) {
	r, err := s.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	out, err := r.Edit(ctx, ops, authorKind, author, rationale)
	if err != nil {
		return nil, err
	}
	return out.Result, nil
}

// Revert undoes a change set.
func (s schemaEdits) Revert(ctx context.Context, csID, reviewer string, force bool) (*registry.Result, error) {
	res, _, err := s.d.RevertChangeSet(ctx, csID, reviewer, force)
	return res, err
}

// versionNow is the version of the ontology of the context.
func (d *Domains) versionNow(ctx context.Context) (string, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return "", err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return "", err
	}
	return o.VersionString(), nil
}

// wholeChange is the kept change that a change set is a part of, such as the merge of an ontology with its entities and
// documents. It is nil when there is none, or it was undone. A change is kept right after it was made.
func (d *Domains) wholeChange(ctx context.Context, set string) (*AgentChange, error) {
	made, err := d.RegStore.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	row, err := made.Get(ctx, registry.ChangeSets, set)
	if err != nil || row == nil {
		return nil, err
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	near, err := r.Store().Rows(ctx, review.AgentChanges, store.Query{Where: expr.And(expr.IsNull("undone_at"),
		expr.Ge("created_at", row["created_at"])), Order: []expr.Order{expr.Asc("created_at")}, Limit: 5})
	if err != nil {
		return nil, err
	}
	for _, x := range near {
		c := changeOf(x)
		if slices.ContainsFunc(c.kept(), func(k store.Kept) bool { return k.Kind == changeSets && k.ID == set }) {
			return c, nil
		}
	}
	return nil, nil
}

// RevertChangeSet undoes a change set, and what it had moved goes back with it. When it came with entities, such as a
// merge of an ontology, all of that change is undone. It is refused with a store.MovedOn when a fact or an entity still
// needs a class or property that would go, unless force is set. The result has no change set when later changes stand
// in the way, which it lists.
func (d *Domains) RevertChangeSet(ctx context.Context, id, by string, force bool) (*registry.Result, review.Migration,
	error) {
	var res *registry.Result
	var back review.Migration
	err := d.Together(ctx, func(ctx context.Context) error {
		reg, err := d.RegistryIn(ctx)
		if err != nil {
			return err
		}
		was, err := reg.Ontology(ctx, "")
		if err != nil {
			return err
		}
		if res, err = reg.Revert(ctx, id, by, force); err != nil || res.ChangesetID == "" {
			return err
		}
		r, err := d.ReviewIn(ctx)
		if err != nil {
			return err
		}
		if back, err = r.FollowUndo(ctx, was, id, by); err != nil {
			return err
		}
		return d.Unused(ctx, res.Removed(), force)
	})
	if later, ok := errors.AsType[*store.MovedOn](err); ok && later.UsedBy != "" {
		c, lost := d.wholeChange(ctx, id)
		if lost != nil || c == nil {
			return nil, back, cmp.Or(lost, err)
		}
		if err = d.Undo(ctx, c, by, false); err == nil {
			res.Version, err = d.versionNow(ctx)
		}
	}
	if err != nil {
		return nil, back, err
	}
	return res, back, nil
}

// The Connect handlers of every open domain, for rpc.Server.

// Mounts returns the calls of every domain.
func (d *Domains) Mounts() []rpc.Mount {
	asker := &ask.Handler{S: d.Search, Gen: d.Gen, Loop: d.loop(), Infer: logic{d: d}, Docs: writings{d},
		Reads: readings{d}, Groups: hitGroups{d}, Themes: themes{d}, Extra: d.toolsets()}
	return slices.Concat(d.Settings.Calls(), d.LLM.Handler.Calls(), d.Registry.Calls(), d.Knowledge.Calls(),
		d.Extraction.Calls(), d.Search.Calls(), asker.Calls(), d.Alerts.Calls(), d.Reasoner.Calls(),
		(&namespaces.Handler{S: d.Namespaces}).Calls(), d.Tests.Calls(), d.LiveDocs.Calls(), d.Clusters.Calls(),
		d.Records.Calls(), d.Taxonomies.Calls(), d.Rules.Calls(),
		rpc.With(connect.WithReadMaxBytes(maxDocument()), d.Ingest.Calls()...), []rpc.Mount{
			func(opts ...connect.HandlerOption) (string, http.Handler) {
				opts = append(opts, connect.WithInterceptors(people.Observe()))
				return accessv1connect.NewAccessServiceHandler(d.Access, opts...)
			}})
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

// Taxonomies over the other domains: the documents come from the document store, texts are compared with the algorithms
// of the clusters, and a taxonomy that people want in the graph is written there as entities of the class Subject.

// openTaxonomies opens the taxonomies over the documents and the graph.
func (d *Domains) openTaxonomies(ctx context.Context, o Options) error {
	x, err := d.migrated(ctx, o.URL, taxonomies.Schema, taxonomies.Migrations())
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, x, scope.Default, taxonomies.Tables...)
	if err != nil {
		return err
	}
	d.Taxonomies = &taxonomies.Service{Home: st, Jobs: d.Jobs, Docs: d.Docs, Group: TextGroups(d),
		Graph: subjectGraph{d}, Gen: d.Gen}
	d.Settings.Saved = func(ctx context.Context, sc scope.Scope) {
		if err := d.Taxonomies.Rethink(ctx, sc); err != nil {
			slog.WarnContext(ctx, "the taxonomies do not know of new settings yet", "error", err)
		}
	}
	return nil
}

// TextGroups compares texts for the taxonomies with the algorithms of the clusters. Without domains it goes by the
// words alone.
func TextGroups(d *Domains) taxonomies.Grouper { return textGroups{d} }

// textGroups is what TextGroups returns.
type textGroups struct{ d *Domains }

const (
	embedAtOnce = 96   // texts in one call to the embedding model
	embedChars  = 4000 // of a text that it reads
	fewGroups   = 3    // the smallest number of groups that is tried
	groupedBy   = 800  // the texts that the number of groups is chosen with
)

// Meaning reads texts with the embedding model of the scope, nil when there is none or it does not answer. The words
// are compared then.
func (g textGroups) Meaning(ctx context.Context, texts []string) ([][]float32, error) {
	if g.d == nil {
		return nil, nil
	}
	e, err := g.d.meaning(ctx)
	if err != nil || e == nil {
		return nil, err
	}
	out := make([][]float32, 0, len(texts))
	for some := range slices.Chunk(texts, embedAtOnce) {
		short := make([]string, len(some))
		for i, t := range some {
			short[i] = strings.ToValidUTF8(t[:min(len(t), embedChars)], "")
		}
		vs, err := e.Embed(ctx, short)
		if err != nil {
			slog.WarnContext(ctx, "taxonomies compare texts by their words", "error", err)
			return nil, ctx.Err()
		}
		out = append(out, vs...)
	}
	return out, nil
}

// Groups puts vectors into the number of groups that stand apart the clearest.
func (textGroups) Groups(ctx context.Context, vs []taxonomies.Vector, dims, most int) ([]int, error) {
	of := make([]int, len(vs))
	by, err := clusters.Topics.Build(struct{}{}, kset.Algorithm(ctx, clusters.Topics.Name()), nil)
	if err != nil {
		return nil, err
	}
	all := pointsOf(vs, dims, len(vs))
	few := pointsOf(vs, dims, groupedBy)
	best, groups := 0.0, 1
	for k := fewGroups; k <= min(most, len(few.Vectors)/2); k++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if apart := standApart(few, by.Centres(few, k)); apart > best {
			best, groups = apart, k
		}
	}
	if groups == 1 {
		return of, nil
	}
	centres := by.Centres(all, groups)
	for i, v := range all.Vectors {
		of[i], _ = clusters.Closest(v, centres)
	}
	return of, nil
}

// pointsOf are at most n of some vectors, evenly taken.
func pointsOf(vs []taxonomies.Vector, dims, n int) clusters.Points {
	n = min(n, len(vs))
	p := clusters.Points{Dims: dims, Vectors: make([]clusters.Vector, n), Texts: make([]int, n)}
	for i := range n {
		v := vs[i*len(vs)/n]
		p.Vectors[i], p.Texts[i] = clusters.Vector{At: v.At, Val: v.Val}, 1
	}
	return p
}

// standApart is how clearly the groups around some centres stand apart, over all points.
func standApart(p clusters.Points, centres [][]float32) float64 {
	of := make([]int, len(p.Vectors))
	for i, v := range p.Vectors {
		of[i], _ = clusters.Closest(v, centres)
	}
	sum := 0.0
	for _, t := range clusters.Describe(p, of, len(centres)) {
		sum += t.Separation * float64(t.Texts)
	}
	return sum / float64(max(1, len(p.Vectors)))
}

// subjectGraph is the graph as the taxonomies write to it.
type subjectGraph struct{ d *Domains }

// The words of the ontology for taxonomies.
const (
	subjectClass  = "Subject"
	narrowerLabel = "narrower than"
	subjectAuthor = "argus"
)

// Show brings a subject in line with the graph.
func (g subjectGraph) Show(ctx context.Context, n taxonomies.Node) (string, error) {
	class, property, err := g.words(ctx)
	if err != nil {
		return "", err
	}
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return "", err
	}
	id, err := g.entity(ctx, k, class, n)
	if err != nil {
		return "", err
	}
	spans, docs := make([]knowledge.Span, len(n.Quotes)), make([]string, len(n.Quotes))
	for i, q := range n.Quotes {
		spans[i], docs[i] = knowledge.Span{DocID: q.DocID, Start: q.Start, End: q.End, Quote: q.Text}, q.DocID
	}
	if err := k.MentionOnly(ctx, id, docs, subjectAuthor); err != nil {
		return "", err
	}
	if err := k.Mention(ctx, id, class, subjectAuthor, spans); err != nil {
		return "", err
	}
	if err := k.LinkOnly(ctx, id, property, n.Broader, subjectAuthor); err != nil {
		return "", err
	}
	return id, g.link(ctx, k, id, property, n.Broader, spans)
}

// link says what a subject is narrower than, once, also when somebody rejected it. A fact needs a source, so a subject
// without a document has no link yet.
func (subjectGraph) link(ctx context.Context, k *knowledge.Knowledge, id, property, broader string,
	spans []knowledge.Span) error {
	if broader == "" || len(spans) == 0 {
		return nil
	}
	have, err := k.Store().Count(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", property),
		expr.Eq("subject_id", id), expr.Eq("object_id", broader), expr.Ne("status", "retracted")))
	if err != nil || have > 0 {
		return err
	}
	_, err = k.AddFound(ctx, knowledge.SuggestedFact{Fact: knowledge.FactIn{SubjectID: id, PropertyID: property,
		ObjectID: broader, Confidence: 1, Features: map[string]any{knowledge.ClusterFeature: id},
		Evidence: spans[:min(len(spans), fewQuotes)]}}, subjectAuthor)
	return err
}

// entity finds the entity of a subject and calls it by its name, or adds one.
func (subjectGraph) entity(ctx context.Context, k *knowledge.Knowledge, class string, n taxonomies.Node) (string,
	error) {
	var e store.Row
	var err error
	if n.Entity != "" {
		if e, err = k.Entity(ctx, n.Entity); err != nil {
			return "", err
		}
	}
	there := e != nil && knowledge.IsPresent(e)
	name := store.Str(e, "name")
	if !there || name != n.Label && !strings.HasPrefix(name, n.Label+" (") {
		if name, err = freeName(ctx, k, class, n.Label); err != nil {
			return "", err
		}
	}
	if there {
		id := store.Str(e, "id")
		return id, k.Call(ctx, id, name, n.Others, subjectAuthor)
	}
	return k.AddEntity(ctx, knowledge.NewEntity{ClassID: class, Name: name, Aliases: n.Others, Origin: access.Agent,
		Author: subjectAuthor})
}

// words makes sure that the ontology has the class and the property for subjects.
func (g subjectGraph) words(ctx context.Context) (class, property string, err error) {
	o, err := clusterGraph(g).ontology(ctx)
	if err != nil {
		return "", "", err
	}
	named := func() string {
		for _, c := range o.ActiveClasses() {
			if strings.EqualFold(c.Label, subjectClass) {
				return c.ID
			}
		}
		return ""
	}
	if class = named(); class == "" {
		if o, err = g.edit(ctx, registry.Op{"op": "add_class", "label": subjectClass,
			"definition": "A subject of a taxonomy, which documents are filed under"}); err != nil {
			return "", "", err
		}
		class = named()
	}
	p := linkOf(o, narrowerLabel, class, class)
	if p == nil {
		if o, err = g.edit(ctx, registry.Op{"op": "add_property", "kind": "object", "label": narrowerLabel,
			"definition": "Is the subject right under another one in its taxonomy", "domain": class,
			"range": class}); err != nil {
			return "", "", err
		}
		p = linkOf(o, narrowerLabel, class, class)
	}
	if p == nil {
		return "", "", fault.Invalid("The ontology does not take the words for subjects")
	}
	return class, p.ID, nil
}

// edit changes the ontology and returns it as it is then.
func (g subjectGraph) edit(ctx context.Context, op registry.Op) (*registry.Ontology, error) {
	r, err := g.d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	got, err := r.Edit(ctx, []registry.Op{op}, access.Agent, subjectAuthor, "a taxonomy goes to the graph")
	if err != nil {
		return nil, err
	}
	if len(got.Failed) > 0 {
		return nil, fault.Invalid("The ontology does not take the words for subjects: %s", got.Failed[0].Error)
	}
	return clusterGraph(g).ontology(ctx)
}

// Hide takes the entity of a subject out of the graph.
func (g subjectGraph) Hide(ctx context.Context, entity string) error {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	_, err = k.WithdrawCluster(ctx, entity, access.Agent, subjectAuthor)
	return err
}

// Who is on the team of a namespace, as the access domain knows it, and the team of the alerts domain, over the review
// domain.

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

// The agent tools of every domain as one set, for MCP, AskService and the rules.

// Tool runs one agent tool in the context's scope, when the caller has the right it needs. Arguments that do not fit
// are answered with what to pass instead, and a name in the place of an id is understood. No model is called.
func (d *Domains) Tool(ctx context.Context, name string, args []byte) (any, error) {
	if err := tool.Allow(ctx, d.Tools(), name); err != nil {
		return nil, err
	}
	b, err := d.Search.For(ctx)
	if err != nil {
		return nil, err
	}
	a := &ask.Asker{B: b}
	all := d.Tools()
	if i := slices.IndexFunc(all, func(t tool.Tool) bool { return t.Name == name }); i >= 0 {
		if why := all[i].Check(args); why != "" {
			return map[string]any{"error": why}, nil
		}
		if ctx, err = d.Enter(ctx, !all[i].Writes && !all[i].Edits, false); err != nil {
			return nil, err
		}
		if in, ok := asksForNews(args); ok && name == newsTool {
			return d.news(ctx, in)
		}
		meant, why, err := a.Mean(ctx, args)
		if err != nil {
			return nil, err
		}
		if why != "" {
			return map[string]any{"error": why}, nil
		}
		args = meant
	}
	out, err := a.Call(ctx, name, args, nil)
	if errors.Is(err, tool.ErrNoTool) {
		return tool.CallIn(ctx, d.toolsets(), name, args)
	}
	return out, err
}

// Tools lists the agent tools of every domain.
func (d *Domains) Tools() []tool.Tool {
	return tool.All(ask.Tools(), d.toolsets())
}

// toolsets are the tools of the domains besides Ask.
func (d *Domains) toolsets() []tool.Set {
	sets := []tool.Set{reasoner.Toolset{S: d.Reasoner}, review.Toolset{R: d.Review}}
	if d.Views != nil {
		sets = append(sets, d.Views)
	}
	return sets
}

// agentTools are the agent tools of every domain as one set.
type agentTools struct {
	d *Domains
}

// Tools lists the tools.
func (a agentTools) Tools() []tool.Tool {
	return a.d.Tools()
}

// Call runs a tool.
func (a agentTools) Call(ctx context.Context, name string, args []byte) (any, error) {
	return a.d.Tool(ctx, name, args)
}

// Unnamed says which argument with an id holds none, and what was probably meant. A name in the place of an id is
// answered with the id.
func (d *Domains) Unnamed(ctx context.Context, args []byte) (string, error) {
	b, err := d.Search.For(ctx)
	if err != nil {
		return "", err
	}
	meant, why, err := (&ask.Asker{B: b}).Mean(ctx, args)
	if err != nil || why != "" || bytes.Equal(meant, args) {
		return why, err
	}
	return "Ids are needed here, not names. With ids the arguments are " + string(meant) + ".", nil
}

// Which documents name other entities than before, so that pinned clusters are brought in line with those only.

// Touched reads the history of the graph after a place in it. A place is the version of the ontology and the time of
// the last change, taken while no write is under way. With another ontology any document may count.
func (g clusterGraph) Touched(ctx context.Context, since string, most int) ([]string, string, bool, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, "", false, err
	}
	o, err := g.ontology(ctx)
	if err != nil {
		return nil, "", false, err
	}
	was, after, _ := strings.Cut(since, " ")
	upto, err := bookmarkOf(ctx, k.Store(), after)
	if err != nil {
		return nil, "", false, err
	}
	now := o.VersionString() + " " + upto
	if after == "" || was != o.VersionString() {
		return nil, now, true, nil
	}
	news, err := graphNews(ctx, k.Store(), after, most)
	if err != nil || len(news) > most {
		return nil, now, true, err
	}
	docs, all, err := documentsOf(ctx, k.Store(), news, most)
	return docs, now, all, err
}

// bookmarkOf is the time of the last change, or the one before when the writes under way take too long.
func bookmarkOf(ctx context.Context, st *store.Store, before string) (string, error) {
	log := st.Shared("clusters.log "+st.Scope().Key(), func() any { return &store.Patience{} }).(*store.Patience)
	out := before
	_, err := log.Settled(ctx, st, func(ctx context.Context) error {
		got, err := st.Aggregate(ctx, store.Versions, nil, store.Agg{Fn: "max", Col: "tx_from"},
			store.Agg{Fn: "max", Col: "tx_to"})
		if err != nil {
			return err
		}
		from, _ := got[0].(string)
		to, _ := got[1].(string)
		out = max(before, from, to)
		return nil
	})
	return out, err
}

// graphNews reads the versions that began or ended after a time: of mentions, of entities, and of facts that lost their
// sources, because other documents may still say them.
func graphNews(ctx context.Context, st *store.Store, after string, most int) ([]store.Row, error) {
	kinds := expr.Or(expr.In("kind", knowledge.Mentions.Name, knowledge.Entities.Name),
		expr.And(expr.Eq("kind", knowledge.Assertions.Name), expr.InField("data", "status", "retracted")))
	var out []store.Row
	for _, col := range []string{"tx_from", "tx_to"} {
		rows, err := st.RawRows(ctx, store.Versions, store.Query{Where: expr.And(expr.Gt(col, after), kinds),
			Cols: []string{"kind", "id", "data"}, Limit: most + 1})
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// documentsOf are the documents that versions are about. It is true when they cannot be told or are too many.
func documentsOf(ctx context.Context, st *store.Store, news []store.Row, most int) ([]string, bool, error) {
	docs, entities := map[string]bool{}, map[string]bool{}
	for _, v := range news {
		data := store.Map(v, "data")
		switch store.Str(v, "kind") {
		case knowledge.Entities.Name:
			entities[store.Str(v, "id")] = true
		case knowledge.Assertions.Name:
			entities[store.Str(data, "subject_id")] = true
		default:
			docs[store.Str(data, "doc_id")] = true
		}
	}
	for some := range slices.Chunk(slices.Sorted(maps.Keys(entities)), docsAtOnce) {
		rows, err := st.Rows(ctx, knowledge.Mentions, store.Query{Where: expr.In("entity_id", some...),
			Cols: []string{"doc_id"}, Limit: most + 1})
		if err != nil {
			return nil, false, err
		}
		for _, r := range rows {
			docs[store.Str(r, "doc_id")] = true
		}
		if len(rows) > most || len(docs) > most {
			return nil, true, nil
		}
	}
	return slices.Sorted(maps.Keys(docs)), docs[""], nil
}

// The version log as RDF: every version of every fact is a reified rdf:Statement, every version of a class or property
// a bt:ElementVersion, each with both of its intervals. A missing bt:validTo or bt:txTo means the interval is open.

// allVersions is a limit no version log reaches.
const allVersions = 10_000_000

// bt is a term of the bitemporal vocabulary.
func bt(name string) rdf.Term { return rdf.I(rdf.BT + name) }

// intervals writes both intervals of a version and who made it.
func intervals(g *rdf.Graph, u rdf.Term, v store.Row) {
	for _, k := range [][2]string{{"valid_from", "validFrom"}, {"valid_to", "validTo"}, {"tx_from", "txFrom"},
		{"tx_to", "txTo"}} {
		if at := store.Str(v, k[0]); at != "" {
			g.Add(u, bt(k[1]), rdf.TimeLiteral(at))
		}
	}
	g.Add(u, rdf.I(rdf.PROV+"wasAttributedTo"), rdf.L(basic.Show(v["author_kind"])+":"+basic.Show(v["author"])))
}

// factObject is the object of a fact version: an entity, or its value typed by the property's range.
func factObject(o *registry.Ontology, d map[string]any) (rdf.Term, bool) {
	if id := basic.String(d["object_id"]); id != "" {
		return rdf.I(rdf.RES + id), true
	}
	if d["value_norm"] == nil {
		return rdf.Term{}, false
	}
	p, ok := o.Get(o.Resolve(basic.String(d["property_id"]))).(*registry.PropertyDef)
	if ok && p != nil && p.Kind == "data" {
		return literalOf(p.Range, basic.String(d["value_norm"])), true
	}
	return rdf.L(basic.String(d["value_norm"])), true
}

// factVersion writes one version of a fact as a statement.
func factVersion(g *rdf.Graph, o *registry.Ontology, v store.Row) {
	d, u := store.Map(v, "data"), rdf.I(rdf.RES+store.Str(v, "vid"))
	obj, ok := factObject(o, d)
	if !ok || basic.String(d["subject_id"]) == "" {
		return
	}
	pid := o.Resolve(basic.String(d["property_id"]))
	if pid == "" {
		pid = basic.String(d["property_id"])
	}
	typ := rdf.I(rdf.RDF + "type")
	g.Add(u, typ, rdf.I(rdf.RDF+"Statement"))
	g.Add(u, typ, bt("FactVersion"))
	g.Add(u, rdf.I(rdf.RDF+"subject"), rdf.I(rdf.RES+basic.String(d["subject_id"])))
	g.Add(u, rdf.I(rdf.RDF+"predicate"), registry.IRI(pid))
	g.Add(u, rdf.I(rdf.RDF+"object"), obj)
	g.Add(u, bt("versionOf"), rdf.I(rdf.RES+store.Str(v, "id")))
	intervals(g, u, v)
	g.Add(u, bt("state"), rdf.L(basic.Show(d["status"])))
	g.Add(u, bt("assertionStatus"), rdf.L(basic.Show(d["assertion_status"])))
	if c, ok := d["confidence"].(float64); ok {
		g.Add(u, bt("confidence"), rdf.Typed(strconv.FormatFloat(c, 'f', -1, 64), rdf.XSD+"double"))
	}
	if r := store.Str(v, "reason"); r != "" {
		g.Add(u, bt("reason"), rdf.L(r))
	}
	if p := store.Str(v, "prev_vid"); p != "" {
		g.Add(u, bt("previousVersion"), rdf.I(rdf.RES+p))
	}
}

// factHistory writes every version of every fact, but for those about what waits for a fixed list or was rejected, and
// returns the open version of each fact by the fact's id.
func (d *Domains) factHistory(ctx context.Context, out *rdf.Graph) (map[string]rdf.Term, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(store.Live(ctx), "")
	if err != nil {
		return nil, err
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := k.Store().Range(ctx, store.Window{Kind: "assertions", Limit: allVersions})
	if err != nil {
		return nil, err
	}
	aside, err := knowledge.AsideIn(ctx, k.Store())
	if err != nil {
		return nil, err
	}
	vs = slices.DeleteFunc(vs, func(v store.Row) bool {
		d := store.Map(v, "data")
		return aside[store.Str(d, "subject_id")] || aside[store.Str(d, "object_id")]
	})
	for _, p := range []string{"validFrom", "validTo", "txFrom", "txTo"} {
		out.Add(bt(p), rdf.I(rdf.RDF+"type"), rdf.I(rdf.OWL+"DatatypeProperty"))
	}
	open := map[string]rdf.Term{}
	for _, v := range vs {
		factVersion(out, o, v)
		if u := rdf.I(rdf.RES + store.Str(v, "vid")); store.Str(v, "tx_to") == "" &&
			out.Has(u, rdf.I(rdf.RDF+"type"), bt("FactVersion")) {
			open[store.Str(v, "id")] = u
		}
	}
	return open, nil
}

// schemaHistory writes every version of every class and property.
func (d *Domains) schemaHistory(ctx context.Context, out *rdf.Graph) error {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	for _, kind := range []string{"class", "property"} {
		vs, err := reg.St.Range(ctx, store.Window{Kind: kind, Limit: allVersions})
		if err != nil {
			return err
		}
		for _, v := range vs {
			elementVersion(out, kind, v)
		}
	}
	return nil
}

// elementVersion writes one version of a class or property.
func elementVersion(g *rdf.Graph, kind string, v store.Row) {
	d := store.Map(v, "data")
	u := registry.IRI(store.Str(v, "id") + "/v/" + store.Str(v, "vid"))
	g.Add(u, rdf.I(rdf.RDF+"type"), bt("ElementVersion"))
	g.Add(u, bt("versionOf"), registry.IRI(store.Str(v, "id")))
	g.Add(u, rdf.I(rdf.RDFS+"label"), rdf.L(basic.String(d["label"])))
	g.Add(u, bt("state"), rdf.L(basic.Show(d["status"])))
	if s := basic.String(d["definition"]); s != "" {
		g.Add(u, rdf.I(rdf.SKOS+"definition"), rdf.L(s))
	}
	if p := basic.String(d["parent"]); kind == "class" && p != "" {
		g.Add(u, rdf.I(rdf.RDFS+"subClassOf"), registry.IRI(p))
	}
	if kind == "property" {
		rng := registry.Datatype(basic.String(d["range"]))
		if d["kind"] == "object" {
			rng = registry.IRI(basic.String(d["range"]))
		}
		g.Add(u, rdf.I(rdf.RDFS+"domain"), registry.IRI(basic.String(d["domain"])))
		g.Add(u, rdf.I(rdf.RDFS+"range"), rng)
	}
	intervals(g, u, v)
}

// History is the whole bitemporal knowledge base as RDF, with the review state of each fact on its current version.
func (d *Domains) History(ctx context.Context) (*rdf.Graph, error) {
	out := registry.Bind(rdf.NewGraph())
	if err := d.schemaHistory(ctx, out); err != nil {
		return nil, err
	}
	open, err := d.factHistory(ctx, out)
	if err != nil {
		return nil, err
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	facts, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Order: []expr.Order{expr.Asc("created_at")}})
	if err != nil {
		return nil, err
	}
	tags, err := (&exports{d: d}).tags(ctx)
	if err != nil {
		return nil, err
	}
	annotate(out, facts, tags, func(id string) (rdf.Term, bool) { u, ok := open[id]; return u, ok })
	return out, nil
}
