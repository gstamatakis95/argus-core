// Package opensearch keeps the search documents in OpenSearch, behind the index port (ports/search).
//
// There is one index per kind of document (<prefix>-entities, -facts, -documents, -chunks, -schema) and a small one
// for where the documents of each scope and layer stand (<prefix>-state). From search.Format 2 on the names have the
// format in them (<prefix>-f2-entities). A document carries head and body for the words, a vector field per vector
// size, every scalar or list as a keyword f_<field> for filters, and the projected document itself, stored but not
// indexed.
//
// The indexes are shared by every tenant, which keeps the shard count flat. A document's id starts with its scope, it
// is routed by tenant, it carries f_tenant and f_namespace, and every read, count and delete filters on both. The
// scope comes from the caller's context in core, never from a request body.
//
// The URL is opensearch+http://host:9200 or opensearch+https://user:password@host. ?prefix= names the indexes, and two
// databases never share a prefix. A host whose cluster wants more than a password, such as signed requests, gives a
// Signer.
package opensearch

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// batchBytes is how large a bulk request may grow before it is sent.
const batchBytes = 4 << 20

// Index stores and ranks documents in OpenSearch.
type Index struct {
	c      *client
	prefix string
	format int
	mu     sync.Mutex
	ready  bool
	fields map[string]map[int]bool
}

var (
	_ search.Index  = (*Index)(nil)
	_ search.Keeper = (*Index)(nil)
)

// Signer adds to a request what the cluster wants to see before it answers. body is what the request sends.
type Signer func(ctx context.Context, req *http.Request, body []byte) error

// Options are what a URL does not say. Every one may be left out.
type Options struct {
	Prefix string // names the indexes when the URL does not (argus)
	Sign   Signer // goes over every request
}

// Open reads the URL. The cluster is first asked when something is written or searched.
func Open(raw string, o Options) (*Index, error) {
	c, prefix, err := parseURL(raw)
	if err != nil {
		return nil, err
	}
	c.sign = o.Sign
	return &Index{c: c, prefix: cmp.Or(prefix, o.Prefix, "argus"), format: search.Format,
		fields: map[string]map[int]bool{}}, nil
}

// Name is opensearch.
func (x *Index) Name() string {
	return "opensearch"
}

// name is the index of a kind.
func (x *Index) name(kind string) string {
	return x.nameIn(x.format, kind)
}

// nameIn is the index of a kind in one format of the documents.
func (x *Index) nameIn(format int, kind string) string {
	if format == 1 {
		return x.prefix + "-" + kind
	}
	return fmt.Sprintf("%s-f%d-%s", x.prefix, format, kind)
}

// Setup creates the indexes that are missing. Processes may race to do it.
func (x *Index) Setup(ctx context.Context) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.ready {
		return nil
	}
	for _, kind := range search.Kinds {
		if err := x.create(ctx, kind, mapping(kind)); err != nil {
			return err
		}
	}
	state := obj{"settings": obj{"index": obj{"number_of_shards": 1, "number_of_replicas": 0}},
		"mappings": obj{"dynamic": false, "properties": obj{}}}
	if err := x.create(ctx, "state", state); err != nil {
		return err
	}
	if err := x.forget(ctx); err != nil {
		return err
	}
	x.ready, x.fields = true, map[string]map[int]bool{}
	return nil
}

// forget deletes the indexes of formats that nobody goes back to: all but the one before this one.
func (x *Index) forget(ctx context.Context) error {
	for format := 1; format < x.format-1; format++ {
		for _, kind := range append([]string{"state"}, search.Kinds...) {
			err := x.c.call(ctx, http.MethodDelete, "/"+x.nameIn(format, kind), nil, nil)
			if err != nil && !is(err, http.StatusNotFound, "") {
				return err
			}
		}
	}
	return nil
}

// create makes one index unless it exists.
func (x *Index) create(ctx context.Context, kind string, body obj) error {
	err := x.c.call(ctx, http.MethodHead, "/"+x.name(kind), nil, nil)
	if err == nil {
		return nil
	}
	if !is(err, http.StatusNotFound, "") {
		return err
	}
	err = x.c.call(ctx, http.MethodPut, "/"+x.name(kind), body, nil)
	if is(err, http.StatusBadRequest, "resource_already_exists_exception") {
		return nil
	}
	return err
}

// analysis folds words as core's own index does: no case, no accents (Greek ones included, which asciifolding leaves,
// and those written as a character of their own) and one form of sigma.
var analysis = obj{
	"char_filter": obj{"accents": obj{"type": "pattern_replace", "pattern": "[\\u0300-\\u036f]", "replacement": ""}},
	"filter":      obj{"greek": obj{"type": "lowercase", "language": "greek"}},
	"analyzer": obj{"folding": obj{"tokenizer": "standard", "char_filter": []string{"accents"},
		"filter": []string{"greek", "asciifolding"}}},
}

// mapping is the mapping of a kind, vector fields are added when the first vector of a size is written.
func mapping(kind string) obj {
	settings := obj{"number_of_shards": 1, "number_of_replicas": 0, "refresh_interval": "1s",
		"analysis": analysis}
	if search.HasVector(kind) {
		settings["knn"] = true
	}
	text := obj{"type": "text", "analyzer": "folding"}
	return obj{"settings": obj{"index": settings}, "mappings": obj{
		"dynamic_templates": []obj{{"filters": obj{"match": "f_*",
			"mapping": obj{"type": "keyword", "ignore_above": 8191}}}},
		"properties": obj{"id": obj{"type": "keyword"}, "gen": obj{"type": "keyword"}, "body": text,
			"doc": obj{"type": "object", "enabled": false},
			"head": obj{"type": "text", "analyzer": "folding",
				"fields": obj{"prefix": obj{"type": "search_as_you_type", "analyzer": "folding"}}}}}}
}

// hasVectors tells whether a kind has a field for vectors of a size, asking the cluster when it is not known yet.
func (x *Index) hasVectors(ctx context.Context, kind string, dims int) (bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.fields[kind][dims] {
		return true, nil
	}
	var got map[string]struct {
		Mappings struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"mappings"`
	}
	if err := x.c.call(ctx, http.MethodGet, "/"+x.name(kind)+"/_mapping", nil, &got); err != nil {
		return false, err
	}
	known := map[int]bool{}
	for _, m := range got {
		for f := range m.Mappings.Properties {
			if n, err := strconv.Atoi(strings.TrimPrefix(f, "vector_")); err == nil {
				known[n] = true
			}
		}
	}
	x.fields[kind] = known
	return known[dims], nil
}

// addVectors adds the field for vectors of a size.
func (x *Index) addVectors(ctx context.Context, kind string, dims int) error {
	ok, err := x.hasVectors(ctx, kind, dims)
	if ok || err != nil {
		return err
	}
	field := obj{"type": "knn_vector", "dimension": dims,
		"method": obj{"name": "hnsw", "engine": "lucene", "space_type": "cosinesimil"}}
	return x.c.call(ctx, http.MethodPut, "/"+x.name(kind)+"/_mapping",
		obj{"properties": obj{vectorField(dims): field}}, nil)
}

// key is the id of a document in the shared index.
func key(s search.Scope, id string) string {
	return s.Key() + ":" + id
}

// Put writes documents.
func (x *Index) Put(ctx context.Context, s search.Scope, kind string, docs []search.Doc) error {
	return x.put(ctx, s, kind, "", docs)
}

// put writes documents marked with the write that made them.
func (x *Index) put(ctx context.Context, s search.Scope, kind, gen string, docs []search.Doc) error {
	if err := x.Setup(ctx); err != nil {
		return err
	}
	b := x.bulk(ctx, s)
	for _, d := range docs {
		if n := len(d.Vector()); n > 0 && search.HasVector(kind) {
			if err := x.addVectors(ctx, kind, n); err != nil {
				return err
			}
		}
		src, err := source(s, kind, gen, d)
		if err != nil {
			return err
		}
		if err := b.add("index", x.name(kind), key(s, d.Str("id")), src); err != nil {
			return err
		}
	}
	return b.flush()
}

// Remove drops documents. One that is not there is fine.
func (x *Index) Remove(ctx context.Context, s search.Scope, kind string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := x.Setup(ctx); err != nil {
		return err
	}
	b := x.bulk(ctx, s)
	for _, id := range ids {
		if err := b.add("delete", x.name(kind), key(s, id), nil); err != nil {
			return err
		}
	}
	return b.flush()
}

// Replace writes the new documents and then deletes those of the scope that this write did not make, so a search
// meanwhile finds old or new documents and never none.
func (x *Index) Replace(ctx context.Context, s search.Scope, kind string, docs []search.Doc) error {
	gen := rand.Text()
	if err := x.put(ctx, s, kind, gen, docs); err != nil {
		return err
	}
	q := obj{"query": obj{"bool": obj{"filter": mine(s), "must_not": term("gen", gen)}}}
	return x.c.call(ctx, http.MethodPost, "/"+x.name(kind)+"/_delete_by_query?conflicts=proceed&refresh=true&routing="+
		url.QueryEscape(s.Tenant), q, nil)
}

// bulk collects writes of one scope and sends them in batches.
type bulk struct {
	ctx   context.Context
	x     *Index
	route string
	buf   bytes.Buffer
}

// bulk starts a batch of writes.
func (x *Index) bulk(ctx context.Context, s search.Scope) *bulk {
	return &bulk{ctx: ctx, x: x, route: s.Tenant}
}

// add appends one write and sends the batch when it is full.
func (b *bulk) add(op, index, id string, src any) error {
	enc := json.NewEncoder(&b.buf)
	if err := enc.Encode(obj{op: obj{"_index": index, "_id": id, "routing": b.route}}); err != nil {
		return err
	}
	if src != nil {
		if err := enc.Encode(src); err != nil {
			return err
		}
	}
	if b.buf.Len() < batchBytes {
		return nil
	}
	return b.flush()
}

// flush sends what is collected and waits until searches see it.
func (b *bulk) flush() error {
	if b.buf.Len() == 0 {
		return nil
	}
	var res struct {
		Errors bool `json:"errors"`
		Items  []map[string]struct {
			ID    string          `json:"_id"`
			Error json.RawMessage `json:"error"`
		} `json:"items"`
	}
	err := b.x.c.send(b.ctx, http.MethodPost, "/_bulk?refresh=true", "application/x-ndjson", b.buf.Bytes(), &res)
	b.buf.Reset()
	if err != nil || !res.Errors {
		return err
	}
	var bad []error
	for _, it := range res.Items {
		for _, r := range it {
			if r.Error != nil && len(bad) < 3 {
				bad = append(bad, fmt.Errorf("%s: %s", r.ID, r.Error))
			}
		}
	}
	return fmt.Errorf("opensearch refused some writes: %w", errors.Join(bad...))
}

// Counts is the number of documents per kind.
func (x *Index) Counts(ctx context.Context, s search.Scope) (map[string]int, error) {
	if err := x.Setup(ctx); err != nil {
		return nil, err
	}
	var reqs []request
	for _, k := range search.Kinds {
		reqs = append(reqs, request{k, obj{"size": 0, "track_total_hits": true,
			"query": obj{"bool": obj{"filter": mine(s)}}}})
	}
	res, err := x.msearch(ctx, s, reqs)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for i, k := range search.Kinds {
		out[k] = res[i].Hits.Total.Value
	}
	return out, nil
}

// request is one search of a kind.
type request struct {
	kind string
	body obj
}

// answer is what a search returns.
type answer struct {
	Error json.RawMessage `json:"error"`
	Hits  struct {
		Total struct {
			Value int `json:"value"`
		} `json:"total"`
		Hits []struct {
			Score  float64         `json:"_score"`
			Source json.RawMessage `json:"_source"`
		} `json:"hits"`
	} `json:"hits"`
}

// msearch runs searches of one scope in one round trip.
func (x *Index) msearch(ctx context.Context, s search.Scope, reqs []request) ([]answer, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range reqs {
		if err := enc.Encode(obj{"index": x.name(r.kind), "routing": s.Tenant}); err != nil {
			return nil, err
		}
		if err := enc.Encode(r.body); err != nil {
			return nil, err
		}
	}
	var res struct {
		Responses []answer `json:"responses"`
	}
	if err := x.c.send(ctx, http.MethodPost, "/_msearch", "application/x-ndjson", buf.Bytes(), &res); err != nil {
		return nil, err
	}
	if len(res.Responses) != len(reqs) {
		return nil, fmt.Errorf("opensearch answered %d of %d searches", len(res.Responses), len(reqs))
	}
	for i, r := range res.Responses {
		if r.Error != nil {
			return nil, fmt.Errorf("opensearch refused a search of %s: %s", reqs[i].kind, r.Error)
		}
	}
	return res.Responses, nil
}

// Rank ranks one kind's candidates by words and by vectors in one round trip.
func (x *Index) Rank(ctx context.Context, s search.Scope, q search.Query) (search.Ranked, error) {
	out := search.Ranked{Lists: map[string][]string{}, Scores: map[string]map[string]float64{},
		Docs: map[string]search.Doc{}}
	names, reqs, err := x.plan(ctx, s, q, &out)
	if err != nil || len(reqs) == 0 {
		return out, err
	}
	res, err := x.msearch(ctx, s, reqs)
	if err != nil {
		return out, err
	}
	for i, name := range names {
		out.Scores[name] = map[string]float64{}
		for _, h := range res[i].Hits.Hits {
			d, err := restore(h.Source, len(q.Vec))
			if err != nil {
				return out, err
			}
			id, score := d.Str("id"), h.Score
			if name == "vector" {
				score = 2*h.Score - 1
			}
			out.Lists[name], out.Scores[name][id], out.Docs[id] = append(out.Lists[name], id), score, d
		}
	}
	return out, nil
}

// plan decides which searches a query needs and names the lists they fill. A list without a search stays empty.
func (x *Index) plan(ctx context.Context, s search.Scope, q search.Query, out *search.Ranked) ([]string, []request,
	error) {
	if err := x.Setup(ctx); err != nil {
		return nil, nil, err
	}
	flt, err := filters(s, q)
	if err != nil {
		return nil, nil, err
	}
	fields := []string{"doc"}
	if q.Vectors && len(q.Vec) > 0 {
		fields = append(fields, vectorField(len(q.Vec)))
	}
	var names []string
	var reqs []request
	if q.Wants("bm25") {
		out.Lists["lexical"], out.Order = []string{}, append(out.Order, "lexical")
		if strings.TrimSpace(q.Text) != "" {
			names, reqs = append(names, "lexical"), append(reqs, request{q.Kind, lexical(q, flt, fields)})
		}
	}
	if len(q.Vec) > 0 && search.HasVector(q.Kind) && q.Wants("vector") {
		out.Lists["vector"], out.Order = []string{}, append(out.Order, "vector")
		ok, err := x.hasVectors(ctx, q.Kind, len(q.Vec))
		if err != nil {
			return nil, nil, err
		}
		if ok {
			names, reqs = append(names, "vector"), append(reqs, request{q.Kind, nearest(q, flt, fields)})
		}
	}
	return names, reqs, nil
}

// State reads where the documents of one layer of a scope stand, false when they were never built or the index is gone.
func (x *Index) State(ctx context.Context, s search.Scope, layer string) (search.State, bool, error) {
	var got struct {
		Source search.State `json:"_source"`
	}
	err := x.c.call(ctx, http.MethodGet, "/"+x.name("state")+"/_doc/"+url.PathEscape(key(s, layer))+"?routing="+
		url.QueryEscape(s.Tenant), nil, &got)
	if is(err, http.StatusNotFound, "") {
		x.mu.Lock()
		x.ready = x.ready && !is(err, http.StatusNotFound, "index_not_found")
		x.mu.Unlock()
		return search.State{}, false, nil
	}
	return got.Source, err == nil, err
}

// Keep writes where the documents of one layer of a scope stand.
func (x *Index) Keep(ctx context.Context, s search.Scope, layer string, st search.State) error {
	if err := x.Setup(ctx); err != nil {
		return err
	}
	return x.c.call(ctx, http.MethodPut, "/"+x.name("state")+"/_doc/"+url.PathEscape(key(s, layer))+
		"?refresh=true&routing="+url.QueryEscape(s.Tenant), st, nil)
}

// Drop deletes every index, for tests.
func (x *Index) Drop(ctx context.Context) error {
	for _, kind := range append([]string{"state"}, search.Kinds...) {
		if err := x.c.call(ctx, http.MethodDelete, "/"+x.name(kind)+"?ignore_unavailable=true", nil, nil); err != nil {
			return err
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready = false
	return nil
}

// Ready tells whether the cluster takes reads and writes.
func (x *Index) Ready(ctx context.Context) error {
	var h struct {
		Status string `json:"status"`
	}
	if err := x.c.call(ctx, http.MethodGet, "/_cluster/health", nil, &h); err != nil {
		return err
	}
	if h.Status == "red" {
		return errors.New("the cluster is red")
	}
	return nil
}
