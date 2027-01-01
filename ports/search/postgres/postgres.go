// Package postgres keeps the search documents in Postgres, behind the index port (ports/search). Postgres's own full
// text search finds them by their words, and pgvector by their vectors. Both are in every Postgres a cloud rents out.
//
// The documents have a schema of their own, in the database of Argus or in any other, with one table per kind of
// document, one with the terms they are found by, one that counts the words, and one for where the documents of each
// scope and layer stand. The name of the schema has search.Format in it. All of it is a copy that Argus builds again
// when it is gone, so this package makes its tables itself and needs no migration.
//
// Postgres sees words the way core does. What is indexed is not the text but its folded words (textutil.Words), so
// case, accents and the alphabet need no dictionary of Postgres. A word that no document has, and the last one, which
// may not be typed to the end, also stand for the words that begin like them or are one or two letters away.
//
// Postgres ranks without knowing how rare a word is, which BM25 needs. So the words table counts in how many documents
// of a namespace and kind each word is, and the ranking is BM25 over these counts. Nothing of another tenant is in it.
package postgres

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// Index stores and ranks documents in Postgres.
type Index struct {
	db    *pg.DB
	ext   map[string]string // the quoted schema each extension lives in
	mu    sync.Mutex
	sizes map[string]bool // the vector indexes that are known to exist, by name
}

var (
	_ search.Index  = (*Index)(nil)
	_ search.Keeper = (*Index)(nil)
)

// Schema is the schema of the documents of this version. A name keeps two databases of Argus apart that share one
// Postgres for search, and is empty when the documents are beside the data.
func Schema(name string) string {
	return schemaOf(name, search.Format)
}

// schemaOf is the schema of a format of the documents.
func schemaOf(name string, format int) string {
	return fmt.Sprintf("%s_f%d", cmp.Or(strings.ReplaceAll(name, "-", "_"), "search_index"), format)
}

// Open connects and makes what is missing: the extensions, the schema and its tables.
func Open(ctx context.Context, url, name string) (*Index, error) {
	d, err := pg.Open(ctx, url, Schema(name))
	if err != nil {
		return nil, away(ctx, err)
	}
	x := &Index{db: d, ext: map[string]string{}, sizes: map[string]bool{}}
	if err := x.setup(ctx, name); err != nil {
		d.Close()
		return nil, err
	}
	return x, nil
}

// Name is postgres.
func (x *Index) Name() string { return "postgres" }

// Close closes the connections.
func (x *Index) Close() { x.db.Close() }

// Drop deletes the documents of every scope, for tests.
func (x *Index) Drop(ctx context.Context) error { return x.db.Drop(ctx) }

// isAway is what a caller reads when Postgres does not answer.
const isAway = "search does not answer right now, try again in a moment"

// away says so when an error means that Postgres was not reached or is going down. A caller who stopped waiting gets
// the error as it is.
func away(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	var never *pgconn.ConnectError
	var refused *pgconn.PgError
	if errors.As(err, &never) || errors.As(err, &refused) && strings.HasPrefix(refused.Code, "57P") ||
		err != nil && pgconn.SafeToRetry(err) {
		return fault.Away(err, isAway)
	}
	return err
}

// The tables. A document has its folded words, the values that filters compare, both time axes, and itself as it is
// handed back.

// extensions are what this package needs of Postgres.
var extensions = []string{"vector", "fuzzystrmatch"}

// noExtensions says what to do about a Postgres that lacks one.
const noExtensions = "search needs the extension %[1]s in this Postgres: %[2]w. Have an administrator of it run " +
	"CREATE EXTENSION %[1]s once. Where its files are missing, install the package pgvector or use the image " +
	"pgvector/pgvector. search_url can also name another Postgres for search alone, or be memory:// to search in " +
	"this process"

// tables makes everything but the indexes of the vectors, which depend on their size. terms has the live documents,
// each with its words and the values that filters ask for. It has no wall, since Postgres reads no index for a text
// search behind one. It gives out nothing but ids, and what belongs to them is behind the wall.
const tables = `CREATE TABLE words (
  tenant text NOT NULL, namespace text NOT NULL, kind text NOT NULL, word text COLLATE "C" NOT NULL, n bigint NOT NULL,
  PRIMARY KEY (tenant, namespace, kind, word));
CREATE TABLE terms (
  tenant text NOT NULL, namespace text NOT NULL, kind text NOT NULL, id text NOT NULL,
  valid_from text COLLATE "C" NOT NULL, valid_to text COLLATE "C" NOT NULL,
  tx_from text COLLATE "C" NOT NULL, tx_to text COLLATE "C" NOT NULL,
  length int NOT NULL, terms tsvector NOT NULL, PRIMARY KEY (tenant, namespace, kind, id))
  WITH (toast_tuple_target = 8160);
ALTER TABLE terms ALTER terms SET STORAGE EXTERNAL;
CREATE INDEX terms_terms ON terms USING gin (terms) WITH (fastupdate = off);
CREATE INDEX terms_valid ON terms (tenant, namespace, kind, valid_from);
CREATE INDEX terms_tx ON terms (tenant, namespace, kind, tx_from);
CREATE TABLE states (
  tenant text NOT NULL, namespace text NOT NULL, layer text NOT NULL, state jsonb NOT NULL,
  PRIMARY KEY (tenant, namespace, layer));`

// kindTable makes the table of a kind. hash tells whether a document changed at all.
const kindTable = `CREATE TABLE {kind} (
  tenant text NOT NULL, namespace text NOT NULL, id text NOT NULL, live boolean NOT NULL, words text NOT NULL,
  valid_from text COLLATE "C" NOT NULL, valid_to text COLLATE "C" NOT NULL,
  tx_from text COLLATE "C" NOT NULL, tx_to text COLLATE "C" NOT NULL,
  vec {vector}.vector, doc json NOT NULL, hash bytea NOT NULL,
  PRIMARY KEY (tenant, namespace, id));`

// wall keeps the rows of a table apart by scope, for its owner too.
const wall = `ALTER TABLE {table} ENABLE ROW LEVEL SECURITY;
ALTER TABLE {table} FORCE ROW LEVEL SECURITY;
CREATE POLICY scope_wall ON {table} USING (tenant = current_setting('argus.tenant', true)
  AND namespace = current_setting('argus.namespace', true));`

// setupLock lets one process at a time make or change the tables.
const setupLock = "SELECT pg_advisory_xact_lock(hashtext('argus search index'))"

// setup makes what is missing under a lock, and deletes the documents of formats that nobody goes back to: all but the
// one before this one.
func (x *Index) setup(ctx context.Context, name string) error {
	return x.raw(ctx, scope.Default, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, setupLock+`, set_config('client_min_messages', 'warning', true)`); err != nil {
			return err
		}
		for _, e := range extensions {
			if err := x.extension(ctx, tx, e); err != nil {
				return err
			}
		}
		var there bool
		if err := tx.QueryRow(ctx, "SELECT to_regclass('states') IS NOT NULL").Scan(&there); err != nil {
			return err
		}
		if there {
			return nil
		}
		for format := 1; format < search.Format-1; format++ {
			if _, err := tx.Exec(ctx, "DROP SCHEMA IF EXISTS "+quote(schemaOf(name, format))+" CASCADE"); err != nil {
				return err
			}
		}
		return x.create(ctx, tx)
	})
}

// extension installs one extension where it is missing and notes its schema. It brings it to the version of its files
// when it may, which is when the same user made it.
func (x *Index) extension(ctx context.Context, tx pgx.Tx, name string) error {
	if _, err := tx.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+name+" SCHEMA public"); err != nil {
		return fmt.Errorf(noExtensions, name, err)
	}
	var schema string
	var old bool
	if err := tx.QueryRow(ctx, `SELECT nspname, extversion <> default_version AND pg_has_role(extowner, 'USAGE')
		FROM pg_extension JOIN pg_namespace n ON n.oid = extnamespace JOIN pg_available_extensions ON name = extname
		WHERE extname = $1`, name).Scan(&schema, &old); err != nil {
		return err
	}
	x.ext[name] = quote(schema)
	if !old {
		return nil
	}
	_, err := tx.Exec(ctx, "ALTER EXTENSION "+name+" UPDATE")
	return err
}

// create makes the tables.
func (x *Index) create(ctx context.Context, tx pgx.Tx) error {
	sql := []string{tables}
	for _, t := range append([]string{"words", "states"}, search.Kinds...) {
		if slices.Contains(search.Kinds, t) {
			sql = append(sql, x.sql(t, kindTable))
		}
		sql = append(sql, strings.ReplaceAll(wall, "{table}", t))
	}
	_, err := tx.Exec(ctx, strings.Join(sql, "\n"))
	return err
}

// sql fills in the table of a kind, and the schemas of the extensions.
func (x *Index) sql(kind, text string) string {
	return strings.NewReplacer("{kind}", kind, "{vector}", x.ext["vector"], "{fuzzy}", x.ext["fuzzystrmatch"]).
		Replace(text)
}

// quote writes a name as an identifier.
func quote(name string) string { return pgx.Identifier{name}.Sanitize() }

// raw runs fn in a transaction of a scope.
func (x *Index) raw(ctx context.Context, s search.Scope, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return away(ctx, x.db.Raw(ctx, s, fn))
}

// The longest vectors that pgvector has an index for, as single and as half precision. Longer ones are compared one by
// one.
const (
	longestVector = 2000
	longestHalf   = 4000
)

// vectorType is the type that vectors of a size are indexed as, empty for none.
func (x *Index) vectorType(dims int) string {
	kind := "vector"
	switch {
	case dims > longestHalf:
		return ""
	case dims > longestVector:
		kind = "halfvec"
	}
	return fmt.Sprintf("%s.%s(%d)", x.ext["vector"], kind, dims)
}

// known tells whether the index for vectors of a size exists.
func (x *Index) known(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.sizes[name] {
		return true, nil
	}
	var there bool
	err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&there)
	return there, err
}

// indexVectors makes the index for each size of vectors that a write brought. Tenants may use different embedders, and
// an index has one size. It is made after the rows are written, which is many times faster than filling it row by row,
// and by one process, since a container often lacks the shared memory for several.
func (x *Index) indexVectors(ctx context.Context, tx pgx.Tx, kind string, missing map[int]string) error {
	if len(missing) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('maintenance_work_mem', '1GB', true),
		set_config('max_parallel_maintenance_workers', '0', true)`); err != nil {
		return err
	}
	for dims, name := range missing {
		t := x.vectorType(dims)
		ops := x.ext["vector"] + ".vector_cosine_ops"
		if dims > longestVector {
			ops = x.ext["vector"] + ".halfvec_cosine_ops"
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s USING hnsw ((vec::%s) %s)
			WHERE %s.vector_dims(vec) = %d`, name, kind, t, ops, x.ext["vector"], dims)); err != nil {
			return err
		}
	}
	return nil
}

// missing are the vector indexes that rows need and that are not there, by size. The first of them takes the lock of
// the setup, so that two processes do not make one at the same time.
func (x *Index) missing(ctx context.Context, tx pgx.Tx, kind string, rows []row) (map[int]string, error) {
	out := map[int]string{}
	for _, r := range rows {
		n := len(r.vec)
		if n == 0 || out[n] != "" || x.vectorType(n) == "" {
			continue
		}
		name := kind + "_vec_" + strconv.Itoa(n)
		there, err := x.known(ctx, tx, name)
		if err != nil {
			return nil, err
		}
		if !there {
			out[n] = name
		}
	}
	if len(out) > 0 {
		if _, err := tx.Exec(ctx, setupLock); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// learned notes that the vector indexes of rows exist, once their transaction is kept.
func (x *Index) learned(kind string, rows []row) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, r := range rows {
		if n := len(r.vec); n > 0 {
			x.sizes[kind+"_vec_"+strconv.Itoa(n)] = true
		}
	}
}

// Writing.

// head are the fields a person types to find a document: names, labels, titles.
var head = map[string][]string{"entities": {"name", "aliases"}, "facts": {"subject_name", "object_name",
	"property_label"}, "chunks": {"title"}, "schema": {"label", "aliases"}, "documents": {"title"}}

// body are the fields with the rest of a document's text.
var body = map[string][]string{"entities": {"summary"}, "facts": {"text", "value_norm", "quotes"}, "chunks": {"text"},
	"schema": {"definition", "hint"}, "documents": {"body"}}

const (
	opening     = 600     // characters of a source's text that a search result carries. The source is a row of its own
	headWeight  = 3       // how often the words of the head are indexed: a name counts more than running text
	longestWord = 60      // characters of a word that is found although it was typed wrong
	longestTerm = 1000    // bytes of a word or a value that is found at all
	mostTerms   = 900_000 // bytes of the terms of one document, Postgres takes up to a megabyte
	mostRepeats = 255     // how often a word counts at most, all that Postgres keeps
	batchRows   = 500     // how many rows are sent at once
	manyRows    = 1000    // from how many rows on Postgres is asked to count them, so that it plans well at once
)

// row is a document as it is stored.
type row struct {
	id, words, terms string
	length           int // how many words it has
	live             bool
	doc              []byte
	times            [4]string
	vec              []float32
	hash             []byte
}

// texts writes a value the way core compares filter values, every one as text.
func texts(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, texts(e)...)
		}
		return out
	case string:
		return []string{x}
	case bool:
		if x {
			return []string{"True"}
		}
		return []string{"False"}
	case int:
		return []string{strconv.Itoa(x)}
	case int64:
		return []string{strconv.FormatInt(x, 10)}
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<62 {
			return []string{strconv.FormatInt(int64(x), 10)}
		}
		return []string{strconv.FormatFloat(x, 'g', -1, 64)}
	}
	return nil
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

// isLive is the rule that makes a document of a kind a candidate at all.
func isLive(kind string, d search.Doc) bool {
	switch kind {
	case "entities":
		return d.Str("status") == "active"
	case "facts":
		return d.Bool("live")
	case "schema":
		return d.Bool("active")
	}
	return d.Str("status") != "superseded"
}

// rowOf makes the stored form of a document.
func rowOf(kind string, d search.Doc) (row, error) {
	r := row{id: d.Str("id"), live: isLive(kind, d)}
	if r.id == "" {
		return r, fmt.Errorf("a document of kind %s has no id", kind)
	}
	if search.HasVector(kind) {
		r.vec = d.Vector()
	}
	kept, filters := search.Doc{}, []string{}
	for k, v := range d {
		if k == "vector" {
			continue
		}
		kept[k] = v
		if filtered[k] {
			filters = append(filters, valuesOf(k, v)...)
		}
	}
	if b := []rune(d.Str("body")); kind == "documents" && len(b) > opening {
		kept["body"] = string(b[:opening])
	}
	names := strings.Join(textutil.Words(textOf(d, head[kind])), " ") + " "
	r.words = strings.Repeat(names, headWeight) + strings.Join(textutil.Words(textOf(d, body[kind])), " ")
	r.terms, r.length = termsOf(r.words, filters)
	for i, k := range []string{"valid_from", "valid_to", "tx_from", "tx_to"} {
		r.times[i] = cmp.Or(d.Str(k), open[i%2])
	}
	var err error
	if r.doc, err = json.Marshal(kept); err != nil {
		return r, err
	}
	r.hash = r.sum()
	return r, nil
}

// open are the times in place of a start and an end that are not known. They come before and after every other.
var open = [2]string{"", "~"}

// filtered are the fields that a query can filter by, next to the id.
var filtered = map[string]bool{"class_id": true, "class_path": true, "classes": true, "review": true,
	"property_id": true, "ends": true, "doc_id": true, "doc_ids": true, "source_type": true}

// valuesOf writes the values of a field as terms. No word has the sign between them.
func valuesOf(field string, v any) []string {
	var out []string
	for _, t := range texts(v) {
		if t = strings.ReplaceAll(t, "\x00", ""); len(t) <= longestTerm {
			out = append(out, field+"="+t)
		}
	}
	return out
}

// quoted writes a term as Postgres reads it.
func quoted(term string) string {
	return "'" + strings.NewReplacer("'", "''", `\`, `\\`).Replace(term) + "'"
}

// places are the signs before the first place of a word and before each other one.
var places = [2]string{":", ","}

// termsOf writes the words of a document and the values of its filters as a tsvector, and counts the words. A word has
// as many places as it is often in the document, which is how the ranking knows.
func termsOf(words string, filters []string) (string, int) {
	var b strings.Builder
	for _, f := range filters {
		b.WriteString(quoted(f) + " ")
	}
	often, length := map[string]int{}, 0
	for w := range strings.FieldsSeq(words) {
		often[w], length = often[w]+1, length+1
	}
	size := b.Len()
	for w, n := range often {
		n = min(n, mostRepeats)
		if size += len(w) + 4 + 2*n; len(w) > longestTerm || size > mostTerms {
			continue
		}
		b.WriteString(quoted(w))
		for i := range n {
			b.WriteString(places[min(i, 1)] + strconv.Itoa(i+1))
		}
		b.WriteByte(' ')
	}
	return b.String(), length
}

// sum is a hash over all that is stored. Everything but the words and the vector follows from the document itself.
func (r row) sum() []byte {
	h := sha256.New()
	_, _ = h.Write([]byte(r.words))
	_, _ = h.Write(r.doc)
	_ = binary.Write(h, binary.LittleEndian, r.vec)
	return h.Sum(nil)
}

// rowsOf makes the rows of documents in the order of their ids, so that two writers take them in the same order, and
// the last one of each id.
func rowsOf(kind string, docs []search.Doc) ([]row, error) {
	by := map[string]row{}
	for _, d := range docs {
		r, err := rowOf(kind, d)
		if err != nil {
			return nil, err
		}
		by[r.id] = r
	}
	out := make([]row, 0, len(by))
	for _, id := range basic.SortedKeys(by) {
		out = append(out, by[id])
	}
	return out, nil
}

// putSQL writes a document.
const putSQL = `INSERT INTO {kind} (tenant, namespace, id, live, words, valid_from, valid_to, tx_from, tx_to, vec, doc,
  hash) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::real[]::{vector}.vector, $11, $12)
ON CONFLICT (tenant, namespace, id) DO UPDATE SET live = excluded.live, words = excluded.words,
  valid_from = excluded.valid_from, valid_to = excluded.valid_to, tx_from = excluded.tx_from, tx_to = excluded.tx_to,
  vec = excluded.vec, doc = excluded.doc, hash = excluded.hash`

// termsSQL writes the terms of a document.
const termsSQL = `INSERT INTO terms (tenant, namespace, kind, id, valid_from, valid_to, tx_from, tx_to, length, terms)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text::tsvector)
ON CONFLICT (tenant, namespace, kind, id) DO UPDATE SET valid_from = excluded.valid_from,
  valid_to = excluded.valid_to, tx_from = excluded.tx_from, tx_to = excluded.tx_to, length = excluded.length,
  terms = excluded.terms`

// write stores rows.
func (x *Index) write(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, rows []row) error {
	missing, err := x.missing(ctx, tx, kind, rows)
	if err != nil {
		return err
	}
	sql, home, hidden := x.sql(kind, putSQL), quoted(home(s, kind)), []string{}
	for part := range slices.Chunk(rows, batchRows) {
		b := &pgx.Batch{}
		for _, r := range part {
			b.Queue(sql, s.Tenant, s.Namespace, r.id, r.live, r.words, r.times[0], r.times[1], r.times[2], r.times[3],
				r.vec, r.doc, r.hash)
			if !r.live {
				hidden = append(hidden, r.id)
				continue
			}
			b.Queue(termsSQL, s.Tenant, s.Namespace, kind, r.id, r.times[0], r.times[1], r.times[2], r.times[3],
				r.length, home+" "+r.terms)
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return err
		}
	}
	if err := dropTerms(ctx, tx, s, kind, hidden); err != nil {
		return err
	}
	return x.indexVectors(ctx, tx, kind, missing)
}

// dropTerms makes documents impossible to find.
func dropTerms(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, "DELETE FROM terms WHERE tenant = $1 AND namespace = $2 AND kind = $3 AND id = ANY ($4)",
		s.Tenant, s.Namespace, kind, ids)
	return err
}

// The names under which the words table counts the documents of a kind and all their words. No word is like them.
const (
	allDocs  = ""
	allWords = " "
)

// tally adds the words of a live document to counts, or takes them away.
func tally(counts map[string]int64, live bool, words string, by int64) {
	if !live {
		return
	}
	seen := map[string]bool{}
	for w := range strings.FieldsSeq(words) {
		counts[allWords] += by
		if !seen[w] && len(w) <= longestTerm && utf8.RuneCountInString(w) <= longestWord {
			seen[w] = true
			counts[w] += by
		}
	}
	counts[allDocs] += by
}

// countSQL adds to the counts of words, or sets them.
const countSQL = `INSERT INTO words AS w (tenant, namespace, kind, word, n)
SELECT $1, $2, $3, word, n FROM unnest($4::text[], $5::bigint[]) u (word, n)
ON CONFLICT (tenant, namespace, kind, word) DO UPDATE SET n = excluded.n + CASE WHEN $6 THEN w.n ELSE 0 END
WHERE $6 OR w.n <> excluded.n`

// count writes counts of words, as differences or as what they are now.
func count(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, counts map[string]int64, add bool) error {
	words, n, less := make([]string, 0, len(counts)), make([]int64, 0, len(counts)), []string{}
	for _, w := range basic.SortedKeys(counts) {
		if c := counts[w]; c != 0 {
			words, n = append(words, w), append(n, c)
			if c < 0 {
				less = append(less, w)
			}
		}
	}
	if _, err := tx.Exec(ctx, countSQL, s.Tenant, s.Namespace, kind, words, n, add); err != nil || len(less) == 0 {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM words WHERE tenant = $1 AND namespace = $2 AND kind = $3 AND word = ANY ($4)
		AND n <= 0`, s.Tenant, s.Namespace, kind, less)
	return err
}

// changing runs fn in a transaction that alone changes the documents of a kind in a scope, so that the counts of their
// words stay right.
func (x *Index) changing(ctx context.Context, s search.Scope, kind string,
	fn func(context.Context, pgx.Tx) error) error {
	return x.raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(concat_ws('/', 'argus search', "+
			"$1::text, $2::text, $3::text), 0))", s.Tenant, s.Namespace, kind); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

// uncount takes the words of documents, as they are stored, away from counts, and gives the hashes of these documents.
func uncount(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, ids []string, keep map[string][]byte,
	counts map[string]int64) (map[string][]byte, error) {
	rows, err := tx.Query(ctx, "SELECT id, live, words, hash FROM "+kind+
		" WHERE tenant = $1 AND namespace = $2 AND id = ANY ($3)", s.Tenant, s.Namespace, ids)
	if err != nil {
		return nil, err
	}
	same := map[string][]byte{}
	var id, words string
	var live bool
	var hash []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &live, &words, &hash}, func() error {
		if bytes.Equal(keep[id], hash) {
			same[id] = hash
			return nil
		}
		tally(counts, live, words, -1)
		return nil
	})
	return same, err
}

// Put writes documents, those that are there as they are excepted.
func (x *Index) Put(ctx context.Context, s search.Scope, kind string, docs []search.Doc) error {
	if len(docs) == 0 {
		return nil
	}
	rows, err := rowsOf(kind, docs)
	if err != nil {
		return err
	}
	ids, hashes := idsOf(rows)
	if err := x.changing(ctx, s, kind, func(ctx context.Context, tx pgx.Tx) error {
		counts := map[string]int64{}
		same, err := uncount(ctx, tx, s, kind, ids, hashes, counts)
		if err != nil {
			return err
		}
		changed := slices.DeleteFunc(slices.Clone(rows), func(r row) bool { return same[r.id] != nil })
		if len(changed) == 0 {
			return nil
		}
		for _, r := range changed {
			tally(counts, r.live, r.words, 1)
		}
		if err := x.write(ctx, tx, s, kind, changed); err != nil {
			return err
		}
		return count(ctx, tx, s, kind, counts, true)
	}); err != nil {
		return err
	}
	x.learned(kind, rows)
	return nil
}

// idsOf are the ids of rows, and the hash of each.
func idsOf(rows []row) ([]string, map[string][]byte) {
	ids, hashes := make([]string, len(rows)), make(map[string][]byte, len(rows))
	for i, r := range rows {
		ids[i], hashes[r.id] = r.id, r.hash
	}
	return ids, hashes
}

// Remove drops documents. One that is not there is fine.
func (x *Index) Remove(ctx context.Context, s search.Scope, kind string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return x.changing(ctx, s, kind, func(ctx context.Context, tx pgx.Tx) error {
		counts := map[string]int64{}
		if _, err := uncount(ctx, tx, s, kind, ids, nil, counts); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM "+kind+" WHERE tenant = $1 AND namespace = $2 AND id = ANY ($3)",
			s.Tenant, s.Namespace, ids); err != nil {
			return err
		}
		if err := dropTerms(ctx, tx, s, kind, ids); err != nil {
			return err
		}
		return count(ctx, tx, s, kind, counts, true)
	})
}

// Replace makes a kind hold exactly docs, in one transaction, so a search meanwhile finds the old documents. Those that
// are there already stay as they are.
func (x *Index) Replace(ctx context.Context, s search.Scope, kind string, docs []search.Doc) error {
	rows, err := rowsOf(kind, docs)
	if err != nil {
		return err
	}
	if err := x.changing(ctx, s, kind, func(ctx context.Context, tx pgx.Tx) error {
		return x.replace(ctx, tx, s, kind, rows)
	}); err != nil {
		return err
	}
	x.learned(kind, rows)
	if len(rows) < manyRows {
		return nil
	}
	return x.raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "ANALYZE "+kind+", words, terms")
		return err
	})
}

// replace is Replace in its transaction. The words are counted anew.
func (x *Index) replace(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, rows []row) error {
	ids, hashes := idsOf(rows)
	counts := map[string]int64{}
	for _, r := range rows {
		tally(counts, r.live, r.words, 1)
	}
	for _, del := range []struct {
		sql  string
		args []any
	}{{"DELETE FROM " + kind + " WHERE tenant = $1 AND namespace = $2 AND id <> ALL ($3)", []any{ids}},
		{"DELETE FROM terms WHERE tenant = $1 AND namespace = $2 AND kind = $3 AND id <> ALL ($4)", []any{kind, ids}},
		{"DELETE FROM words WHERE tenant = $1 AND namespace = $2 AND kind = $3 AND word <> ALL ($4)",
			[]any{kind, basic.SortedKeys(counts)}}} {
		if _, err := tx.Exec(ctx, del.sql, append([]any{s.Tenant, s.Namespace}, del.args...)...); err != nil {
			return err
		}
	}
	there, err := tx.Query(ctx, "SELECT id, hash FROM "+kind+" WHERE tenant = $1 AND namespace = $2", s.Tenant,
		s.Namespace)
	if err != nil {
		return err
	}
	var id string
	var hash []byte
	if _, err := pgx.ForEachRow(there, []any{&id, &hash}, func() error {
		if bytes.Equal(hashes[id], hash) {
			delete(hashes, id)
		}
		return nil
	}); err != nil {
		return err
	}
	changed := slices.DeleteFunc(slices.Clone(rows), func(r row) bool { return hashes[r.id] == nil })
	if err := x.write(ctx, tx, s, kind, changed); err != nil {
		return err
	}
	return count(ctx, tx, s, kind, counts, false)
}

// Counts is the number of documents per kind.
func (x *Index) Counts(ctx context.Context, s search.Scope) (map[string]int, error) {
	parts := make([]string, len(search.Kinds))
	for i, k := range search.Kinds {
		parts[i] = "SELECT '" + k + "', count(*) FROM " + k + " WHERE tenant = $1 AND namespace = $2"
	}
	out := map[string]int{}
	err := x.raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, strings.Join(parts, " UNION ALL "), s.Tenant, s.Namespace)
		if err != nil {
			return err
		}
		var kind string
		var n int
		_, err = pgx.ForEachRow(rows, []any{&kind, &n}, func() error {
			out[kind] = n
			return nil
		})
		return err
	})
	return out, err
}

// State reads where the documents of one layer of a scope stand, false when they were never built.
func (x *Index) State(ctx context.Context, s search.Scope, layer string) (search.State, bool, error) {
	var st search.State
	err := x.raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT state FROM states WHERE tenant = $1 AND namespace = $2 AND layer = $3",
			s.Tenant, s.Namespace, layer).Scan(&st)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return st, false, nil
	}
	return st, err == nil, err
}

// Keep writes where the documents of one layer of a scope stand.
func (x *Index) Keep(ctx context.Context, s search.Scope, layer string, st search.State) error {
	return x.raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO states (tenant, namespace, layer, state) VALUES ($1, $2, $3, $4)
			ON CONFLICT (tenant, namespace, layer) DO UPDATE SET state = excluded.state`, s.Tenant, s.Namespace,
			layer, st)
		return err
	})
}

// Ranking.

// The floor of a vector match, and how much of each list is read.
const (
	floor    = 0.15   // the cosine that a match must be above, that of core's in-process index
	wider    = 3      // how many times the asked results are looked at before names and phrases put them in order
	leastEf  = 200    // how many near vectors the index keeps in view, at least
	mostEf   = 1000   // and at most, which is all that pgvector takes
	mostPool = 2000   // the most documents that are put in order
	large    = 2000   // from how many documents on a namespace leaves out words that most of them have
	few      = 10_000 // up to how many candidates have their vectors compared one by one, without an index
)

// statement is a query under construction.
type statement struct {
	where []string
	args  []any
}

// arg adds a value and gives its placeholder.
func (q *statement) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

// and adds a condition, %s stands for the value.
func (q *statement) and(cond string, v any) {
	q.where = append(q.where, strings.ReplaceAll(cond, "%s", q.arg(v)))
}

// axis adds the conditions of one time axis: a point must fall inside the interval, a period must overlap it.
func (q *statement) axis(name, at, from, to string) {
	if at != "" {
		q.and(name+"_from <= %s", at)
		q.and(name+"_to > %s", at)
	}
	if to != "" {
		q.and(name+"_from < %s", to)
	}
	if from != "" {
		q.and(name+"_to > %s", from)
	}
}

// anyOf writes a text search for one of some terms. It is a tree that halves them, since Postgres goes down one step
// for each term of a plain list, and gives up on a long one.
func anyOf(terms []string) string {
	if len(terms) == 1 {
		return quoted(terms[0])
	}
	half := len(terms) / 2
	return "(" + anyOf(terms[:half]) + " | " + anyOf(terms[half:]) + ")"
}

// home is the term that every live document of a kind in a scope has. It keeps the documents of others out while the
// index is read, and not only afterwards.
func home(s search.Scope, kind string) string {
	return "@" + kind + "/" + s.Namespace + "/" + s.Tenant
}

// membersOf are the members of a set, sorted.
func membersOf(set map[string]bool) []string {
	out := []string{}
	for _, id := range slices.Sorted(maps.Keys(set)) {
		if set[id] {
			out = append(out, id)
		}
	}
	return out
}

// candidates are the conditions that every result must meet.
type candidates struct {
	terms  string   // as a text search
	ids    []string // one of these, unless any is set
	any    bool
	narrow bool // whether anything but the scope and the time leaves documents out
}

// candidatesOf reads the conditions of a query.
func candidatesOf(s search.Scope, q search.Query) (candidates, error) {
	out := candidates{terms: quoted(home(s, q.Kind)), any: true}
	among := func(set []string) {
		if !out.any {
			set = slices.DeleteFunc(slices.Clone(set), func(id string) bool { return !slices.Contains(out.ids, id) })
		}
		out.ids, out.any, out.narrow = set, false, true
	}
	one := func(terms []string) {
		if out.narrow = true; len(terms) == 0 {
			among([]string{})
			return
		}
		out.terms += " & " + anyOf(terms)
	}
	for _, k := range slices.Sorted(maps.Keys(q.Filters)) {
		switch {
		case k == "id":
			among(texts(q.Filters[k]))
		case filtered[k]:
			one(valuesOf(k, q.Filters[k]))
		default:
			return out, fmt.Errorf("unknown filter %q", k)
		}
	}
	if q.IDs != nil {
		among(membersOf(q.IDs))
	}
	if q.Near != nil && q.Kind == "entities" {
		among(membersOf(q.Near))
	} else if q.Near != nil {
		one(valuesOf("ends", membersOf(q.Near)))
	}
	return out, nil
}

// statement are the conditions on the rows of a table in SQL. Both tables name their columns alike.
func (c candidates) statement(s search.Scope, q search.Query) *statement {
	out := &statement{}
	out.and("tenant = %s", s.Tenant)
	out.and("namespace = %s", s.Namespace)
	if !c.any {
		out.and("id = ANY (%s)", append([]string{}, c.ids...))
	}
	w := q.When
	out.axis("valid", w.ValidAt, w.ValidFrom, w.ValidTo)
	out.axis("tx", w.TxAt, w.TxFrom, w.TxTo)
	return out
}

// hit is a ranked document.
type hit struct {
	id     string
	score  float64
	phrase bool
	doc    search.Doc
}

// Rank ranks one kind's candidates by words and by vectors.
func (x *Index) Rank(ctx context.Context, s search.Scope, q search.Query) (search.Ranked, error) {
	out := search.Ranked{Lists: map[string][]string{}, Scores: map[string]map[string]float64{},
		Docs: map[string]search.Doc{}}
	if !slices.Contains(search.Kinds, q.Kind) {
		return out, fmt.Errorf("no documents of kind %q", q.Kind)
	}
	ways := []struct {
		name string
		on   bool
		find func(context.Context, pgx.Tx, search.Scope, search.Query, candidates) ([]hit, error)
	}{{"lexical", q.Wants("bm25"), x.lexical},
		{"vector", len(q.Vec) > 0 && search.HasVector(q.Kind) && q.Wants("vector"), x.nearest}}
	c, err := candidatesOf(s, q)
	if err != nil {
		return out, err
	}
	err = x.raw(ctx, s, func(ctx context.Context, tx pgx.Tx) error {
		for _, w := range ways {
			if !w.on {
				continue
			}
			hits, err := w.find(ctx, tx, s, q, c)
			if err != nil {
				return err
			}
			out.Order, out.Lists[w.name] = append(out.Order, w.name), []string{}
			out.Scores[w.name] = map[string]float64{}
			for _, h := range hits {
				out.Lists[w.name], out.Scores[w.name][h.id] = append(out.Lists[w.name], h.id), h.score
				out.Docs[h.id] = h.doc
			}
		}
		return nil
	})
	return out, err
}

// read runs a query for hits. Its plan is made for these values, since a scope may hold a few documents of the table or
// nearly all of them.
func (x *Index) read(ctx context.Context, tx pgx.Tx, sql string, args []any) ([]hit, error) {
	rows, err := tx.Query(ctx, sql, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (hit, error) {
		var h hit
		var raw []byte
		var vec []float32
		if err := r.Scan(&h.id, &h.score, &h.phrase, &raw, &vec); err != nil {
			return h, err
		}
		if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&h.doc); err != nil {
			return h, err
		}
		if vec != nil {
			h.doc["vector"] = vec
		}
		return h, nil
	})
}

// vectorOf is the column of the vectors when a query wants them back, which costs as much as all the rest.
func vectorOf(q search.Query) string {
	if q.Vectors && len(q.Vec) > 0 {
		return "vec::real[]"
	}
	return "NULL::real[]"
}

// first keeps the best hits, ties by id.
func first(hits []hit, size int) []hit {
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.id, b.id))
	})
	return hits[:min(size, len(hits))]
}

// fewOf are the candidates of a query, nil when there are more than few. A query without conditions reads only how many
// documents there are. Any other asks the terms, which are much smaller than the documents.
func (x *Index) fewOf(ctx context.Context, tx pgx.Tx, s search.Scope, q search.Query, c candidates) ([]string, error) {
	if !c.narrow && q.When == (search.When{}) {
		_, st, err := x.weigh(ctx, tx, s, q.Kind, nil)
		if err != nil || st.docs > few {
			return nil, err
		}
	}
	st := c.statement(s, q)
	st.and("kind = %s", q.Kind)
	if strings.Contains(c.terms, " & ") {
		st.and("terms @@ %s::text::tsquery", c.terms)
	}
	ids := []string{}
	err := tx.QueryRow(ctx, fmt.Sprintf("SELECT ARRAY (SELECT id FROM terms WHERE %s LIMIT %d)",
		strings.Join(st.where, " AND "), few+1), append([]any{pgx.QueryExecModeCacheDescribe}, st.args...)...).
		Scan(&ids)
	if len(ids) > few {
		return nil, err
	}
	return ids, err
}

// nearest ranks by the cosine of the vectors. Few candidates are all compared. Otherwise the index goes on until it has
// enough documents that meet the conditions, but not for ever. When it gave up, all candidates are compared too.
func (x *Index) nearest(ctx context.Context, tx pgx.Tx, s search.Scope, q search.Query, c candidates) ([]hit, error) {
	ids, err := x.fewOf(ctx, tx, s, q, c)
	if err != nil || ids != nil && len(ids) == 0 {
		return nil, err
	}
	st, dims := candidates{ids: ids}.statement(s, search.Query{}), len(q.Vec)
	if ids == nil {
		st = c.statement(s, q)
		st.where = append(st.where, "live")
		if strings.Contains(c.terms, " & ") {
			st.and("id IN (SELECT id FROM terms WHERE tenant = $1 AND namespace = $2 AND terms @@ %s::text::tsquery)",
				c.terms)
		}
	}
	st.where = append(st.where, fmt.Sprintf("%s.vector_dims(vec) = %d", x.ext["vector"], dims))
	way := x.ext["vector"] + ".<=>"
	asked := st.arg(q.Vec) + "::real[]::" + x.ext["vector"] + ".vector"
	if _, err := tx.Exec(ctx, "SELECT set_config('hnsw.ef_search', $1, true), set_config('hnsw.iterative_scan', "+
		"'strict_order', true)", strconv.Itoa(min(max(2*q.Size, leastEf), mostEf))); err != nil {
		return nil, err
	}
	find := func(distance string) ([]hit, error) {
		return x.read(ctx, tx, fmt.Sprintf(`SELECT id, 1 - (%s), false, doc, %s FROM %s WHERE %s ORDER BY %s LIMIT %d`,
			distance, vectorOf(q), q.Kind, strings.Join(st.where, " AND "), distance, q.Size), st.args)
	}
	var hits []hit
	if t := x.vectorType(dims); t != "" && ids == nil {
		if hits, err = find(fmt.Sprintf("vec::%s OPERATOR(%s) (%s)::%s", t, way, asked, t)); err != nil {
			return nil, err
		}
	}
	if len(hits) < q.Size {
		if hits, err = find(fmt.Sprintf("(vec OPERATOR(%s) %s) + 0", way, asked)); err != nil {
			return nil, err
		}
	}
	return first(slices.DeleteFunc(hits, func(h hit) bool { return !(h.score > floor) }), q.Size), nil
}

// word is a word that is searched.
type word struct {
	text   string
	n      float64 // how many documents have it
	weight float64 // how much it counts in a document that has it very often
}

// stats are what BM25 needs to know about the documents of a kind in a scope.
type stats struct{ docs, average float64 }

// BM25 with its usual numbers: how soon a word that comes again stops counting, and how much a long text loses.
const (
	again  = 1.2
	longer = 0.75
)

// weigh gives words their weight by how rare they are, the rarest first, and leaves out those that no document has.
// A word too long to be counted is taken to be in one document.
func (x *Index) weigh(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, asked []word) (
	[]word, stats, error) {
	names := []string{allDocs, allWords}
	for _, w := range asked {
		names = append(names, w.text)
	}
	rows, err := tx.Query(ctx, `SELECT word, n FROM words WHERE tenant = $1 AND namespace = $2 AND kind = $3
		AND word = ANY ($4)`, s.Tenant, s.Namespace, kind, names)
	if err != nil {
		return nil, stats{}, err
	}
	n := map[string]float64{}
	var name string
	var in int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &in}, func() error {
		n[name] = float64(in)
		return nil
	}); err != nil {
		return nil, stats{}, err
	}
	docs := n[allDocs]
	var out []word
	for _, w := range asked {
		if utf8.RuneCountInString(w.text) > longestWord {
			n[w.text] = 1
		}
		if w.n = n[w.text]; w.n > 0 {
			w.weight *= math.Log(1+(docs-w.n+0.5)/(w.n+0.5)) * (again + 1)
			out = append(out, w)
		}
	}
	slices.SortStableFunc(out, func(a, b word) int { return cmp.Compare(a.n, b.n) })
	return out, stats{docs, max(n[allWords]/max(docs, 1), 1)}, nil
}

// score is the BM25 score of a document for words, as SQL. ts_rank of a word gives 6/pi^2 * (1 + 1/4 + 1/9 + ...) with
// as many parts as the word is often in the document, so 1/(r*(1-ts_rank)) - 1/2 is how often, to within a few
// hundredths.
func score(q *statement, words []word, st stats) string {
	short, long := again*(1-longer), again*longer/st.average
	parts := make([]string, len(words))
	for i, w := range words {
		rank := "nullif(ts_rank('{1,1,1,1}', terms, " + q.arg(quoted(w.text)) + "::text::tsquery), 0)"
		often := fmt.Sprintf("1 / (%g::float8 * (1.0000001::float8 - %s)) - 0.5", math.Pi*math.Pi/6, rank)
		parts[i] = fmt.Sprintf("coalesce(%g::float8 * (1 - (%g::float8 + %g::float8 * length) / "+
			"(%s + %g::float8 + %g::float8 * length)), 0)", w.weight, short, long, often, short, long)
	}
	return strings.Join(parts, " + ")
}

// How many documents are ranked.
const (
	reach  = 5000 // about how many documents the rarest words of a question bring in at first
	scored = 32   // how many words of a question are counted while the best documents are found
)

// lexicalSQL reads the best documents by BM25, and tells which have the typed words one after another.
const lexicalSQL = `WITH best AS MATERIALIZED (SELECT id, {score} AS score FROM terms
  WHERE {where} ORDER BY 2 DESC, 1 LIMIT {pool})
SELECT best.id, score, {several} AND strpos(' ' || words || ' ', {phrase}) > 0, doc, {vec} FROM best,
  LATERAL (SELECT * FROM {kind} k WHERE tenant = $1 AND namespace = $2 AND k.id = best.id OFFSET 0) found`

// lexical ranks by the typed words. Postgres has to look at every document that it ranks, and a common word is in very
// many that it alone would never bring to the top. So only the rarest words say which documents are ranked, all words
// say how, and more words bring in documents while those left out could still change the result. A word that most of a
// large namespace has brings in nothing by itself, unless the question has no other.
func (x *Index) lexical(ctx context.Context, tx pgx.Tx, s search.Scope, q search.Query, c candidates) ([]hit, error) {
	typed := textutil.Words(q.Text)
	if len(typed) == 0 || q.Size <= 0 {
		return nil, nil
	}
	asked, err := x.asked(ctx, tx, s, q.Kind, typed)
	if err != nil {
		return nil, err
	}
	words, st, err := x.weigh(ctx, tx, s, q.Kind, asked)
	if err != nil || len(words) == 0 {
		return nil, err
	}
	telling := len(words)
	if !c.narrow && st.docs > large {
		telling = slices.IndexFunc(words, func(w word) bool { return 2*w.n > st.docs })
		if telling <= 0 {
			telling = len(words)
		}
	}
	var hits []hit
	for room, n := float64(reach), 0; n < telling; room *= 8 {
		n = taken(words[:telling], room)
		if hits, err = x.best(ctx, tx, s, q, c, typed, words, n, st); err != nil {
			return nil, err
		}
		if len(hits) >= q.Size && hits[q.Size-1].score >= sumOf(words[n:]) {
			break
		}
	}
	for i := range hits {
		hits[i].score *= boost(q.Kind, hits[i], typed)
	}
	return first(hits, q.Size), nil
}

// taken is how many of the words together are in no more documents than there is room for, one at least.
func taken(words []word, room float64) int {
	n := 0
	for n < len(words) && (n == 0 || room >= words[n].n) {
		room -= words[n].n
		n++
	}
	return n
}

// sumOf is the most that words can add to a score.
func sumOf(words []word) float64 {
	sum := 0.0
	for _, w := range words {
		sum += w.weight
	}
	return sum
}

// best ranks the documents that have one of the first n words.
func (x *Index) best(ctx context.Context, tx pgx.Tx, s search.Scope, q search.Query, c candidates, typed []string,
	words []word, n int, st stats) ([]hit, error) {
	heavy := slices.Clone(words)
	slices.SortStableFunc(heavy, func(a, b word) int { return cmp.Compare(b.weight, a.weight) })
	bring := make([]string, n)
	for i, w := range words[:n] {
		bring[i] = w.text
	}
	out := c.statement(s, q)
	out.and("kind = %s", q.Kind)
	out.and("terms @@ %s::text::tsquery", c.terms+" & "+anyOf(bring))
	sql := strings.NewReplacer("{score}", score(out, heavy[:min(scored, len(heavy))], st), "{where}",
		strings.Join(out.where, " AND "), "{phrase}", out.arg(" "+strings.Join(typed, " ")+" "), "{several}",
		strconv.FormatBool(len(typed) > 1), "{vec}", vectorOf(q), "{pool}",
		strconv.Itoa(min(wider*q.Size, max(mostPool, q.Size))), "{kind}", q.Kind).Replace(lexicalSQL)
	hits, err := x.read(ctx, tx, sql, out.args)
	return first(hits, len(hits)), err
}

// boost is how much more a document counts for having the typed words in its name, and for having them in a row.
func boost(kind string, h hit, typed []string) float64 {
	names, in := textutil.Words(textOf(h.doc, head[kind])), 0
	for _, t := range typed {
		if textutil.AnyPrefix(names, t) {
			in++
		}
	}
	b := 1 + nameBoost*float64(in)/float64(len(typed))
	if h.phrase {
		b *= phraseBoost
	}
	return b
}

// How much a name and a phrase add.
const (
	nameBoost   = 2.0
	phraseBoost = 1.5
)

// How typed words become the words that are searched.
const (
	looseWords = 30  // the longest question whose words may be misspelt or not typed to the end
	mostWords  = 400 // the most different words of a question that are searched
	similar    = 10  // how many words of the documents one typed word stands for
	oneSlip    = 4   // from how many letters on a word may have one wrong
	twoSlips   = 8   // and two
)

// asked are the words that a question searches: every typed word, and for those that may be meant otherwise the words
// they may stand for. A typed word counts twice as much as one that was guessed.
func (x *Index) asked(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, typed []string) ([]word, error) {
	var out []word
	var words []string
	for _, w := range typed {
		if !slices.Contains(words, w) && len(words) < mostWords {
			words, out = append(words, w), append(out, word{text: w, weight: 2})
		}
	}
	if len(typed) > looseWords {
		return out, nil
	}
	guessed, err := x.guesses(ctx, tx, s, kind, words, typed[len(typed)-1])
	for _, w := range guessed {
		if !slices.Contains(words, w) {
			out = append(out, word{text: w, weight: 1})
		}
	}
	return out, err
}

// guessSQL finds the words of the documents that a typed word may stand for: those that begin with it, and those a few
// letters away that begin with the same one. A word that documents have stands for itself, and the last one of a
// question for its longer forms too.
const guessSQL = `WITH t AS (SELECT u.word, slips, EXISTS (SELECT FROM words k WHERE k.tenant = $1
    AND k.namespace = $2 AND k.kind = $3 AND k.word = u.word) AS known
  FROM unnest($4::text[], $5::int[]) u (word, slips))
SELECT DISTINCT g.word FROM t, LATERAL (
  SELECT word FROM words w WHERE w.tenant = $1 AND w.namespace = $2 AND w.kind = $3 AND w.word >= left(t.word, 1)
    AND w.word < left(t.word, 1) || chr(1114111) AND w.word <> t.word AND (starts_with(w.word, t.word)
      OR NOT t.known AND t.slips > 0 AND abs(length(w.word) - length(t.word)) <= t.slips
        AND {fuzzy}.levenshtein_less_equal(w.word, t.word, t.slips) <= t.slips)
  ORDER BY starts_with(w.word, t.word) DESC, length(w.word), w.word LIMIT $6) g
WHERE NOT t.known OR t.word = $7`

// guesses are the words that typed ones may stand for.
func (x *Index) guesses(ctx context.Context, tx pgx.Tx, s search.Scope, kind string, typed []string, last string) (
	[]string, error) {
	var words []string
	var slips []int
	for _, w := range typed {
		n := utf8.RuneCountInString(w)
		if n < 2 || n > longestWord {
			continue
		}
		slip := 0
		switch {
		case n >= twoSlips:
			slip = 2
		case n >= oneSlip:
			slip = 1
		}
		words, slips = append(words, w), append(slips, slip)
	}
	if len(words) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, x.sql(kind, guessSQL), s.Tenant, s.Namespace, kind, words, slips, similar, last)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	slices.Sort(out)
	return out, err
}
