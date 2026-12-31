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
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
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

// The wire: JSON over HTTP to one OpenSearch endpoint, with basic auth from the URL or whatever the host adds to a
// request, and a few retries when the cluster is busy.

// attempts is how often a request is tried when the cluster answers that it is busy or does not answer.
const attempts = 4

// client speaks to one endpoint.
type client struct {
	base string
	user *url.Userinfo
	http *http.Client
	sign Signer
}

// statusError is an answer other than success.
type statusError struct {
	code int
	body string
}

// Error describes the answer.
func (e *statusError) Error() string {
	return fmt.Sprintf("opensearch answered %d: %s", e.code, e.body)
}

// is tells whether err is an answer with a status code whose body holds a text.
func is(err error, code int, text string) bool {
	var e *statusError
	return errors.As(err, &e) && e.code == code && strings.Contains(e.body, text)
}

// parseURL splits opensearch+https://user:password@host?prefix= into a client and the index prefix, empty without one.
func parseURL(raw string) (*client, string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", errors.New("the search URL does not parse")
	}
	engine, scheme, ok := strings.Cut(u.Scheme, "+")
	if !ok {
		scheme = "http"
	}
	if engine != "opensearch" || (scheme != "http" && scheme != "https") || u.Host == "" {
		return nil, "", fmt.Errorf("the search URL must look like opensearch+https://host, not %s://%s", u.Scheme,
			u.Host)
	}
	q := u.Query()
	for name := range q {
		if name != "prefix" {
			return nil, "", fmt.Errorf("the search URL takes ?prefix= and not ?%s=", name)
		}
	}
	return &client{base: scheme + "://" + u.Host + strings.TrimRight(u.Path, "/"), user: u.User,
		http: telemetry.Client("opensearch", &http.Client{Timeout: 60 * time.Second})}, q.Get("prefix"), nil
}

// call sends a JSON body and reads a JSON answer into out (both may be nil).
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = b
	}
	return c.send(ctx, method, path, "application/json", body, out)
}

// isAway is what a caller reads when the cluster does not answer.
const isAway = "search does not answer right now, try again in a moment"

// send sends raw bytes, trying again while the cluster is busy or away. Then the error says that search is away.
func (c *client) send(ctx context.Context, method, path, kind string, body []byte, out any) error {
	var err error
	for i := range attempts {
		var again bool
		if again, err = c.once(ctx, method, path, kind, body, out); !again || ctx.Err() != nil {
			return err
		}
		err = fault.Away(err, isAway)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond << i):
		}
	}
	return err
}

// callRe finds what a path asks for: the first part that starts with an underscore, which no name of an index does.
var callRe = regexp.MustCompile(`/(_[a-z_]+)`)

// once sends a request and tells whether another try may help.
func (c *client) once(ctx context.Context, method, path, kind string, body []byte, out any) (bool, error) {
	if m := callRe.FindStringSubmatch(path); m != nil {
		ctx = telemetry.Calling(ctx, m[1])
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", kind)
	if err := c.authorize(ctx, req, body); err != nil {
		return false, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return true, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 2000))
		busy := res.StatusCode == 429 || (res.StatusCode >= 502 && res.StatusCode <= 504)
		return busy, &statusError{code: res.StatusCode, body: string(text)}
	}
	if out == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return false, err
	}
	return false, json.NewDecoder(res.Body).Decode(out)
}

// authorize adds basic auth, and what the host adds.
func (c *client) authorize(ctx context.Context, req *http.Request, body []byte) error {
	if c.user != nil {
		pw, _ := c.user.Password()
		req.SetBasicAuth(c.user.Username(), pw)
	}
	if c.sign == nil {
		return nil
	}
	return c.sign(ctx, req, body)
}

// A projected document as OpenSearch stores it, and back.

// head are the fields a person types to find a document: names, labels, titles.
var head = map[string][]string{"entities": {"name", "aliases"}, "facts": {"subject_name", "object_name",
	"property_label"}, "chunks": {"title"}, "schema": {"label", "aliases"}, "documents": {"title"}}

// body are the fields with the rest of a document's text.
var body = map[string][]string{"entities": {"summary"}, "facts": {"text", "value_norm", "quotes"}, "chunks": {"text"},
	"schema": {"definition", "hint"}, "documents": {"body"}}

// opening is how much of a source's text a search result carries, in characters. The source is a row of its own.
const opening = 600

// keyword writes a scalar the way core compares filter values: every f_ field is a keyword, whatever its type.
func keyword(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		if x {
			return "True", true
		}
		return "False", true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'g', -1, 64), true
	}
	return "", false
}

// textOf joins the text of some fields.
func textOf(d search.Doc, fields []string) string {
	var out []string
	for _, f := range fields {
		if l := d.Strings(f); l != nil {
			out = append(out, l...)
		} else if s := d.Str(f); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// vectorField names the field of vectors of one size: tenants may use different embedders, and a field has one size.
func vectorField(dims int) string {
	return "vector_" + strconv.Itoa(dims)
}

// source makes the stored form of a document of a scope, gen marks the write that made it.
func source(s search.Scope, kind, gen string, d search.Doc) (map[string]any, error) {
	id := d.Str("id")
	if id == "" {
		return nil, fmt.Errorf("a document of kind %s has no id", kind)
	}
	p := map[string]any{"id": id, "head": textOf(d, head[kind]), "body": textOf(d, body[kind]), "gen": gen}
	kept := search.Doc{}
	for k, v := range d {
		if k == "vector" {
			continue
		}
		kept[k] = v
		if k == "view" || k == "body" || k == "id" {
			continue
		}
		if w, ok := keyword(v); ok {
			p["f_"+k] = w
		} else if l := d.Strings(k); len(l) > 0 {
			p["f_"+k] = l
		}
	}
	if r := []rune(d.Str("body")); kind == "documents" && len(r) > opening {
		kept["body"] = string(r[:opening])
	}
	p["doc"], p["f_tenant"], p["f_namespace"] = kept, s.Tenant, s.Namespace
	if v := d.Vector(); len(v) > 0 && search.HasVector(kind) {
		p[vectorField(len(v))] = v
	}
	return p, nil
}

// restore reads a stored document back, with its vector when it was asked for.
func restore(raw json.RawMessage, dims int) (search.Doc, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	d := search.Doc{}
	if err := json.Unmarshal(all["doc"], &d); err != nil {
		return nil, err
	}
	if v, ok := all[vectorField(dims)]; ok {
		var vec []float32
		if err := json.Unmarshal(v, &vec); err != nil {
			return nil, err
		}
		d["vector"] = vec
	}
	return d, nil
}

// The queries: the live rule of each kind, filters, the two time axes, the subgraph, and the two ways to rank.

// obj is a JSON object.
type obj = map[string]any

// maxTerms is how many values one terms query takes (OpenSearch allows 65,536).
const maxTerms = 60000

// minScore is cosine 0.15 on OpenSearch's (1 + cosine) / 2 scale: the floor of core's in-process index.
const minScore = 0.575

var fieldRe = regexp.MustCompile(`^[a-z_]+$`)

// term is an exact match on one value.
func term(field, value string) obj {
	return obj{"term": obj{field: value}}
}

// not negates a query.
func not(q obj) obj {
	return obj{"bool": obj{"must_not": q}}
}

// anyOf matches when one of the queries does.
func anyOf(qs ...obj) obj {
	return obj{"bool": obj{"should": qs, "minimum_should_match": 1}}
}

// mine confines a query to a scope.
func mine(s search.Scope) []obj {
	return []obj{term("f_tenant", s.Tenant), term("f_namespace", s.Namespace)}
}

// live is the rule that makes a document of a kind a candidate at all.
func live(kind string) obj {
	switch kind {
	case "entities":
		return term("f_status", "active")
	case "facts":
		return term("f_live", "True")
	case "schema":
		return term("f_active", "True")
	}
	return not(term("f_status", "superseded"))
}

// oneOf matches documents whose field holds one of a set of ids, however many there are.
func oneOf(field string, set map[string]bool) obj {
	ids := make([]string, 0, len(set))
	for id, in := range set {
		if in {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) <= maxTerms {
		return obj{"terms": obj{field: ids}}
	}
	var parts []obj
	for c := range slices.Chunk(ids, maxTerms) {
		parts = append(parts, obj{"terms": obj{field: c}})
	}
	return anyOf(parts...)
}

// values reads a filter value as the keywords it may match.
func values(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		for _, e := range x {
			if s, ok := keyword(e); ok {
				out = append(out, s)
			}
		}
	default:
		if s, ok := keyword(v); ok {
			out = append(out, s)
		}
	}
	return out
}

// bound compares a time field, a missing one matching: an interval without a start began long ago, and one without
// an end still holds.
func bound(field, op, value string) obj {
	return anyOf(obj{"range": obj{field: obj{op: value}}}, not(obj{"exists": obj{"field": field}}))
}

// axis are the filters of one time axis: a point must fall inside the interval, a period must overlap it.
func axis(name, at, from, to string) []obj {
	lo, hi := "f_"+name+"_from", "f_"+name+"_to"
	var out []obj
	if at != "" {
		out = append(out, bound(lo, "lte", at), bound(hi, "gt", at))
	}
	if to != "" {
		out = append(out, bound(lo, "lt", to))
	}
	if from != "" {
		out = append(out, bound(hi, "gt", from))
	}
	return out
}

// filters are everything a candidate must match.
func filters(s search.Scope, q search.Query) ([]obj, error) {
	out := append(mine(s), live(q.Kind))
	for k, v := range q.Filters {
		if !fieldRe.MatchString(k) || k == "tenant" || k == "namespace" {
			return nil, fmt.Errorf("unknown filter %q", k)
		}
		out = append(out, obj{"terms": obj{"f_" + k: values(v)}})
	}
	if q.IDs != nil {
		out = append(out, oneOf("id", q.IDs))
	}
	if q.Near != nil && q.Kind == "entities" {
		out = append(out, oneOf("id", q.Near))
	} else if q.Near != nil {
		out = append(out, oneOf("f_ends", q.Near))
	}
	w := q.When
	out = append(out, axis("valid", w.ValidAt, w.ValidFrom, w.ValidTo)...)
	return append(out, axis("tx", w.TxAt, w.TxFrom, w.TxTo)...), nil
}

// OpenSearch refuses a query of more than 1024 clauses. A word is one in every field it is searched in, and with slack
// one for every similar word of the index too.
const (
	looseWords = 30  // the longest question whose words may be misspelt or not typed to the end
	similar    = 10  // how many similar words one word stands for
	mostWords  = 400 // the most different words of a question that are searched
)

// words matches the typed words: each with one edit of slack from four letters on, the whole phrase boosted, and
// the last word as a prefix, since the person may still be typing. Names count three times as much as running text.
// Of a long question every word is searched once and as it is.
func words(q string) obj {
	match := func(q, kind string, more obj, fields ...string) obj {
		m := obj{"query": q, "type": kind, "fields": fields}
		maps.Copy(m, more)
		return obj{"multi_match": m}
	}
	phrase := match(q, "phrase", nil, "head^4", "body^2")
	typed := split(q)
	if len(typed) > looseWords {
		return anyOf(match(strings.Join(distinct(typed), " "), "best_fields", nil, "head^3", "body"), phrase)
	}
	return anyOf(match(q, "best_fields", obj{"fuzziness": "AUTO:4,8", "prefix_length": 1, "max_expansions": similar},
		"head^3", "body"), phrase,
		match(q, "bool_prefix", nil, "head.prefix^2", "head.prefix._2gram", "head.prefix._3gram"))
}

// split cuts a text into words much as the index does, where every sign of Chinese and Japanese is a word.
func split(q string) []string {
	var out []string
	word := ""
	end := func() {
		if word != "" {
			out, word = append(out, word), ""
		}
	}
	for _, r := range strings.ToLower(q) {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana):
			end()
			out = append(out, string(r))
		case unicode.In(r, unicode.L, unicode.M, unicode.N):
			word += string(r)
		default:
			end()
		}
	}
	end()
	return out
}

// distinct are the first different words, mostWords at most.
func distinct(all []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range all {
		if !seen[w] && len(out) < mostWords {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// lexical ranks by the typed words.
func lexical(q search.Query, flt []obj, fields []string) obj {
	return obj{"size": q.Size, "_source": fields, "query": obj{"bool": obj{"must": words(q.Text), "filter": flt}},
		"sort": []any{"_score", obj{"id": "asc"}}}
}

// nearest ranks by the cosine of the vectors. The filters apply during the search, so size results come back when
// there are that many.
func nearest(q search.Query, flt []obj, fields []string) obj {
	k := min(max(q.Size*4, 100), 10000)
	return obj{"size": q.Size, "_source": fields, "min_score": minScore, "query": obj{"knn": obj{
		vectorField(len(q.Vec)): obj{"vector": q.Vec, "k": k, "filter": obj{"bool": obj{"filter": flt}}}}}}
}
