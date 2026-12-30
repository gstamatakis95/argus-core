// Package livedocs is the live documents domain: people describe a document in plain words, argus writes it from the
// facts and passages of the namespace with its sources, and writes it again when what it rests on changes.
//
// A document has sections, and each is written on its own. With a section goes a mark of every source that was read for
// it. When the graph changes, a check reads the same sources again, without a model, and compares the marks. Only the
// sections with a difference are written again, so a model is paid only for real changes and the rest of the document
// stays word for word. A check starts from the write that changed the graph. Nothing runs while nothing happens.
//
// The domain writes and reads sources through the port Writer, which core fills with Ask.
package livedocs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1/livedocsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Task is one section to write or to look up, in the scope of the call's context.
type Task struct {
	Document string   // the name of the document
	About    string   // what the document is about
	Title    string   // of the section
	Asks     string   // what belongs in the section, empty for a document of one part
	Others   []string // the titles of the other sections
	Before   string   // the text of the last time
	AsOf     string   // the day in the world it is about, empty for today
	KnownAt  string   // the moment whose knowledge it is written from, empty for now
	UseModel bool
	Include  *askv1.Include
	Models   *commonv1.Models
	Budget   float64 // in dollars
}

// Mark is one source as it was read. Two marks of one source with the same Sum say the same.
type Mark struct {
	Kind string   `json:"kind"`
	ID   string   `json:"id"`
	Sum  string   `json:"sum"`
	Text string   `json:"text,omitempty"`
	Docs []string `json:"docs,omitempty"`
}

// key names the source of a mark.
func (m Mark) key() string { return m.Kind + ":" + m.ID }

// made tells whether the source was made from facts, as a summary and an inference are.
func (m Mark) made() bool { return m.Kind != "fact" && m.Kind != "passage" }

// Draft is a section as it was written, with the marks of every source that was read for it.
type Draft struct {
	Section  *pb.Section
	Read     []Mark
	SpendUSD float64
	Failed   string // why rules wrote it although a model was asked for
	Passing  bool   // the failure goes away by itself
}

// Writer writes sections and reads what they rest on.
type Writer interface {
	Write(ctx context.Context, t Task) (*Draft, error)
	// Look returns the marks of the sources that Write starts from. It asks no model to write.
	Look(ctx context.Context, t Task) ([]Mark, error)
	// Standing returns the cited facts and passages that are still there, with the marks they have now.
	Standing(ctx context.Context, t Task, cited []Mark) ([]Mark, error)
}

// Service is the domain. Home is any store of the schema.
type Service struct {
	Home   *store.Store
	Jobs   jobs.Store
	Writer Writer

	mu    sync.Mutex
	filed map[scope.Scope]int64 // the last window that a check was filed for
}

// acting is ctx with who writes and why.
func acting(ctx context.Context, st *store.Store, by *commonv1.Author, reason string) context.Context {
	return st.Acting(ctx, store.AuthorKind(by), by.GetId(), reason, true)
}

// argus is the author of what the service writes on its own.
var argus = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_AGENT, Id: "argus"}

// The access actions of LiveDocsService. Whoever may ask reads documents and tries them out, because both answer from
// the sources. Changing and refreshing them is a reviewer's work.

// init registers the actions of the service's procedures.
func init() {
	r, w := access.AskQuery, access.ReviewDecide
	access.Register(map[string]string{
		livedocsv1connect.LiveDocsServiceGetDocumentProcedure:     r,
		livedocsv1connect.LiveDocsServiceListDocumentsProcedure:   r,
		livedocsv1connect.LiveDocsServiceListVersionsProcedure:    r,
		livedocsv1connect.LiveDocsServicePreviewDocumentProcedure: r,
		livedocsv1connect.LiveDocsServiceListTemplatesProcedure:   r,
		livedocsv1connect.LiveDocsServicePutDocumentProcedure:     w,
		livedocsv1connect.LiveDocsServiceDeleteDocumentProcedure:  w,
		livedocsv1connect.LiveDocsServiceRefreshDocumentProcedure: w,
		livedocsv1connect.LiveDocsServiceEditSectionProcedure:     w,
	})
}

// What a cloned namespace must not take over from its source as it was: the writing that was under way.

// CloseCloned gives every document of a clone a state of its own. What a section rests on is only known for the text
// of today. A clone of an earlier moment, whose text is another, starts without it, and the next change has the
// document written again.
func CloseCloned(ctx context.Context, from, to *store.Store) error {
	docs, err := byID(ctx, to, documents)
	if err != nil {
		return err
	}
	was, err := byID(ctx, from, texts)
	if err != nil {
		return err
	}
	now, err := byID(ctx, to, texts)
	if err != nil {
		return err
	}
	have, err := byID(ctx, to, states)
	if err != nil {
		return err
	}
	if _, err := to.Delete(ctx, states, expr.NotNull("id")); err != nil {
		return err
	}
	rows := make([]store.Row, 0, len(docs))
	for id := range docs {
		r := store.Row{"id": id, "status": ready, "again": false, "stale": false, "reasons": []any{},
			"sections": map[string]any{}}
		if s := have[id]; s != nil && reflect.DeepEqual(was[id]["body"], now[id]["body"]) {
			for _, c := range []string{"stale", "reasons", "sections", "checked_at", "written_at"} {
				r[c] = s[c]
			}
		}
		rows = append(rows, r)
	}
	return to.InsertMany(ctx, states, rows)
}

// What people say about a document: its limits, its parts, and what a part asks for.

const (
	maxDocuments = 200 // in one namespace, since each change of the graph has them all checked
	maxSections  = 12
	maxName      = 200
	maxPrompt    = 900
	maxOwnWords  = 20000

	standardBudget = 0.25
	mostBudget     = 20
	standardWait   = 30 // minutes between two refreshes with a model
	mostWait       = 7 * 24 * 60

	// whole is the id of the only section of a document without sections.
	whole = "whole"
)

// checked tidies a definition and refuses one that cannot be written. New sections get an id.
func checked(d *pb.Definition) (*pb.Definition, error) {
	d = proto.CloneOf(d)
	if d == nil {
		return nil, fault.Invalid("describe the document")
	}
	d.Name, d.Prompt = strings.TrimSpace(d.Name), strings.TrimSpace(d.Prompt)
	switch {
	case d.Name == "":
		return nil, fault.Invalid("a document needs a name")
	case d.Prompt == "":
		return nil, fault.Invalid("say what the document is about")
	case tooLong(d.Name, maxName), tooLong(d.Prompt, maxPrompt):
		return nil, fault.Invalid("a name has at most %d characters and a description %d", maxName, maxPrompt)
	}
	if err := limits(d); err != nil {
		return nil, err
	}
	if d.AsOf != "" {
		at, err := bitemporal.NormTime(d.AsOf)
		if err != nil {
			return nil, fault.Invalid("%s", err.Error())
		}
		d.AsOf = at[:min(10, len(at))]
	}
	if d.Refresh == pb.RefreshMode_REFRESH_MODE_UNSPECIFIED {
		d.Refresh = pb.RefreshMode_REFRESH_MODE_ON_CHANGE
	}
	return d, checkSections(d.Sections)
}

// limits refuses what goes past the limits of a document.
func limits(d *pb.Definition) error {
	switch {
	case len(d.Sections) > maxSections:
		return fault.Invalid("a document has at most %d sections", maxSections)
	case !(d.BudgetUsd >= 0 && d.BudgetUsd <= mostBudget) || math.IsNaN(d.BudgetUsd):
		return fault.Invalid("the budget of a refresh is between 0 and %d dollars", mostBudget)
	case d.MinMinutes < 0 || d.MinMinutes > mostWait:
		return fault.Invalid("the time between refreshes is at most a week")
	case d.Include != nil && !restsOnSomething(d):
		return fault.Invalid("a document needs something to rest on: facts, passages, summaries or inferred")
	case !(d.GetInclude().GetMinConfidence() >= 0 && d.GetInclude().GetMinConfidence() <= 1):
		return fault.Invalid("the lowest confidence is between 0 and 1")
	}
	return nil
}

// tooLong tells whether a text has more characters than allowed.
func tooLong(s string, most int) bool { return utf8.RuneCountInString(s) > most }

// restsOnSomething tells whether a definition leaves any kind of source.
func restsOnSomething(d *pb.Definition) bool {
	for _, on := range []*bool{d.Include.Facts, d.Include.Passages, d.Include.Summaries, d.Include.Inferred} {
		if on == nil || *on {
			return true
		}
	}
	return false
}

// checkSections tidies sections and gives new ones an id.
func checkSections(all []*pb.SectionDefinition) error {
	seen := map[string]bool{}
	for i, x := range all {
		x.Title, x.Prompt = strings.TrimSpace(x.Title), strings.TrimSpace(x.Prompt)
		if x.Title == "" {
			return fault.Invalid("section %d needs a title", i+1)
		}
		if tooLong(x.Title, maxName) || tooLong(x.Prompt, maxPrompt) {
			return fault.Invalid("section %d is too long: a title has at most %d characters and a description %d",
				i+1, maxName, maxPrompt)
		}
		if x.Id == "" {
			x.Id = textutil.NewID("lds")
		}
		if seen[x.Id] {
			return fault.Invalid("two sections have the id %s", x.Id)
		}
		seen[x.Id] = true
	}
	return nil
}

// partsOf are the sections to write: those of the definition, or one for the whole document.
func partsOf(d *pb.Definition) []*pb.SectionDefinition {
	if len(d.Sections) == 0 {
		return []*pb.SectionDefinition{{Id: whole}}
	}
	return d.Sections
}

// taskOf is the task of writing one part.
func taskOf(d *pb.Definition, p *pb.SectionDefinition) Task {
	t := Task{Document: d.Name, About: d.Prompt, Title: p.Title, Asks: p.Prompt, AsOf: d.AsOf,
		UseModel: !d.RulesOnly, Include: d.Include, Models: d.Models, Budget: cmp.Or(d.BudgetUsd, standardBudget)}
	if p.Id != whole && p.Prompt == "" {
		t.Asks = p.Title
	}
	for _, o := range partsOf(d) {
		if o.Id != p.Id {
			t.Others = append(t.Others, o.Title)
		}
	}
	return t
}

// styleOf is a mark of what people say about how documents read, empty when no model writes this one.
func styleOf(ctx context.Context, d *pb.Definition) string {
	if d.RulesOnly {
		return ""
	}
	own := guidance.Add(ctx, guidance.Standard(ctx, guidance.Documents), guidance.Documents)
	sum := sha256.Sum256([]byte(own))
	return hex.EncodeToString(sum[:8])
}

// asked is a mark of everything that decides what a part says, except its sources. When it changes the part is written
// again.
func asked(d *pb.Definition, p *pb.SectionDefinition) (string, error) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(&pb.Definition{Prompt: d.Prompt, AsOf: d.AsOf,
		Include: d.Include, Models: d.Models, RulesOnly: d.RulesOnly,
		Sections: []*pb.SectionDefinition{{Title: p.Title, Prompt: p.Prompt}}})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]), err
}

// Documents: making, reading (now and as they were), changing and deleting them, and a person's own words in the place
// of a section.

// lock is the name of the lock under which texts and states change together.
const lock = "texts"

// The writers of a section, and of a document whose sections differ.
const (
	byRules  = "rules"
	byModel  = "model"
	byPerson = "person"
	byMixed  = "mixed"
)

// basis is what a section rests on: the mark of what was asked, of what people say about the style, of every source
// that was read, and those it cites. Turn is the refresh that wrote the section.
type basis struct {
	Asked string            `json:"asked"`
	Style string            `json:"style,omitempty"`
	Read  map[string]string `json:"read"`
	Cited []Mark            `json:"cited"`
	Turn  string            `json:"turn,omitempty"`
}

// basesOf reads the bases of a state row by section.
func basesOf(r store.Row) (map[string]basis, error) {
	out := map[string]basis{}
	b, err := json.Marshal(store.Map(r, "sections"))
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b, &out)
}

// definitionOf reads the definition of a document row.
func definitionOf(r store.Row) (*pb.Definition, error) {
	d := &pb.Definition{}
	return d, store.FromJSON(r["body"], d)
}

// textOf reads the text of a document, an empty one when it was never written.
func textOf(r store.Row) (*pb.Text, error) {
	t := &pb.Text{}
	if r == nil {
		return t, nil
	}
	return t, store.FromJSON(r["body"], t)
}

// stateOf reads the state of a document.
func stateOf(r store.Row) (*pb.State, error) {
	s := &pb.State{Status: pb.Status(pb.Status_value["STATUS_"+strings.ToUpper(store.Str(r, "status"))]),
		Stale: store.Bool(r, "stale"), Note: store.Str(r, "note"), CheckedAt: bitemporal.Stamp(r["checked_at"]),
		WrittenAt: bitemporal.Stamp(r["written_at"]), SpendUsd: store.Float(r, "spend_usd")}
	for _, x := range store.List(r, "reasons") {
		reason := &pb.Reason{}
		if err := store.FromJSON(x, reason); err != nil {
			return nil, err
		}
		s.Reasons = append(s.Reasons, reason)
	}
	return s, nil
}

// documentOf puts a document together from its rows.
func documentOf(row, state, text store.Row) (*pb.Document, error) {
	d, err := definitionOf(row)
	if err != nil {
		return nil, err
	}
	out := &pb.Document{Id: store.Str(row, "id"), Definition: d, CreatedAt: bitemporal.Stamp(row["created_at"]),
		By: store.AuthorOf(row)}
	if out.State, err = stateOf(state); err != nil {
		return nil, err
	}
	if text == nil {
		return out, nil
	}
	if out.Text, err = textOf(text); err != nil {
		return nil, err
	}
	out.State.Writer = writerOf(out.Text)
	return out, nil
}

// writerOf says who wrote a text.
func writerOf(t *pb.Text) string {
	who := ""
	for _, x := range t.Sections {
		if who != "" && who != x.Writer {
			return byMixed
		}
		who = x.Writer
	}
	return who
}

// row reads the row of a document, or fault.ErrNotFound.
func row(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	r, err := st.Get(ctx, documents, id)
	if err == nil && r == nil {
		err = fault.NotFound("there is no live document %s", id)
	}
	return r, err
}

// Put makes a document, or changes the one with the id, and has the sections written that ask for something else now.
func (s *Service) Put(ctx context.Context, sc scope.Scope, id string, d *pb.Definition, by *commonv1.Author) (
	*pb.Document, error) {
	d, err := checked(d)
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	body, err := store.ToJSON(d)
	if err != nil {
		return nil, err
	}
	write := false
	err = st.Exclusive(acting(ctx, st, by, "described"), lock, func(ctx context.Context) error {
		if id == "" {
			write = true
			id, err = create(ctx, st, store.Row{"name": d.Name, "body": body, "author_kind": store.AuthorKind(by),
				"author": by.GetId()})
			return err
		}
		if _, err := row(ctx, st, id); err != nil {
			return err
		}
		if _, err := st.Update(ctx, documents, expr.Eq("id", id), "", store.Row{"name": d.Name,
			"body": body}); err != nil {
			return err
		}
		write, err = arrange(ctx, st, id, d)
		return err
	})
	if err != nil {
		return nil, err
	}
	if write {
		if err := s.file(ctx, st, order{Doc: id}, time.Time{}); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, sc, id, "")
}

// create adds a document that nothing was written for yet.
func create(ctx context.Context, st *store.Store, r store.Row) (string, error) {
	n, err := st.Count(ctx, documents, nil)
	if err != nil {
		return "", err
	}
	if n >= maxDocuments {
		return "", fault.Invalid("a namespace has at most %d live documents", maxDocuments)
	}
	id, err := st.Insert(ctx, documents, r)
	if err != nil {
		return "", err
	}
	_, err = st.Insert(ctx, states, store.Row{"id": id, "status": ready, "again": false, "stale": false,
		"reasons": []any{}, "sections": map[string]any{}})
	return id, err
}

// arrange fits the text of a document to a changed definition: sections that are gone leave, the others follow the
// new order and titles. It tells whether any section has to be written.
func arrange(ctx context.Context, st *store.Store, id string, d *pb.Definition) (bool, error) {
	state, err := st.Get(ctx, states, id)
	if err != nil {
		return false, err
	}
	bases, err := basesOf(state)
	if err != nil {
		return false, err
	}
	was, err := st.Get(ctx, texts, id)
	if err != nil {
		return false, err
	}
	t, err := textOf(was)
	if err != nil {
		return false, err
	}
	now, write := &pb.Text{WrittenAt: t.WrittenAt, SpendUsd: t.SpendUsd}, false
	for _, p := range partsOf(d) {
		want, err := asked(d, p)
		if err != nil {
			return false, err
		}
		x := section(t, p.Id)
		if x != nil {
			x = proto.CloneOf(x)
			x.Title = p.Title
			now.Sections = append(now.Sections, x)
		}
		write = write || x.GetOwnWords() == "" && bases[p.Id].Asked != want
	}
	if was == nil || proto.Equal(t, now) {
		return write, nil
	}
	return write, keepText(ctx, st, id, now)
}

// section finds a section of a text, nil when there is none.
func section(t *pb.Text, id string) *pb.Section {
	i := slices.IndexFunc(t.GetSections(), func(x *pb.Section) bool { return x.Id == id })
	if i < 0 {
		return nil
	}
	return t.Sections[i]
}

// keepText stores the text of a document.
func keepText(ctx context.Context, st *store.Store, id string, t *pb.Text) error {
	body, err := store.ToJSON(t)
	if err != nil {
		return err
	}
	n, err := st.Update(ctx, texts, expr.Eq("id", id), "", store.Row{"body": body})
	if err != nil || n > 0 {
		return err
	}
	_, err = st.Insert(ctx, texts, store.Row{"id": id, "body": body})
	return err
}

// moment reads the time a document is read at. A day stands for its end.
func moment(v string) (string, error) {
	if v == "" || v == "now" {
		return "", nil
	}
	if len(v) == len(time.DateOnly) {
		v += "T23:59:59.999999+00:00"
	}
	at, err := bitemporal.NormTime(v)
	if err != nil {
		return "", fault.Invalid("%s", err.Error())
	}
	return at, nil
}

// Get reads a document with its text, as it was known at a moment when one is given.
func (s *Service) Get(ctx context.Context, sc scope.Scope, id, knownAt string) (*pb.Document, error) {
	at, err := moment(knownAt)
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if at != "" {
		return past(ctx, st, id, at)
	}
	r, err := row(ctx, st, id)
	if err != nil {
		return nil, err
	}
	state, err := st.Get(ctx, states, id)
	if err != nil {
		return nil, err
	}
	text, err := st.Get(ctx, texts, id)
	if err != nil {
		return nil, err
	}
	if err := s.newDay(ctx, []store.Row{state}); err != nil {
		return nil, err
	}
	return documentOf(r, state, text)
}

// past reads a document as it was at a moment.
func past(ctx context.Context, st *store.Store, id, at string) (*pb.Document, error) {
	v, err := st.VersionAt(ctx, documents.Name, id, at)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, fault.NotFound("there was no live document %s then", id)
	}
	r := store.MapCopy(v, "data")
	r["id"] = id
	var text store.Row
	if v, err = st.VersionAt(ctx, texts.Name, id, at); err != nil {
		return nil, err
	}
	if v != nil {
		text = store.Map(v, "data")
	}
	out, err := documentOf(r, store.Row{"status": ready}, text)
	if err != nil {
		return nil, err
	}
	out.KnownAt, out.State.WrittenAt = at, out.Text.GetWrittenAt()
	return out, nil
}

// List lists the documents by name, without their text.
func (s *Service) List(ctx context.Context, sc scope.Scope) ([]*pb.Document, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, documents, store.Query{Order: []expr.Order{expr.Asc("name"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	all, err := st.Rows(ctx, states, store.Query{})
	if err != nil {
		return nil, err
	}
	if err := s.newDay(ctx, all); err != nil {
		return nil, err
	}
	written, err := byID(ctx, st, texts)
	if err != nil {
		return nil, err
	}
	of := map[string]store.Row{}
	for _, r := range all {
		of[store.Str(r, "id")] = r
	}
	out := make([]*pb.Document, len(rows))
	for i, r := range rows {
		id := store.Str(r, "id")
		if out[i], err = documentOf(r, of[id], written[id]); err != nil {
			return nil, err
		}
		out[i].Text = nil
	}
	return out, nil
}

// Current lists the documents about today with the sections that are up to date, for others to read from. With a moment
// it lists them as they were then.
func (s *Service) Current(ctx context.Context, sc scope.Scope, knownAt string) ([]*pb.Document, error) {
	at, err := moment(knownAt)
	if err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if at != "" {
		ctx = store.WithView(ctx, bitemporal.Point{TxAt: at})
	}
	rows, err := st.Rows(ctx, documents, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	written, err := byID(ctx, st, texts)
	if err != nil {
		return nil, err
	}
	now := map[string]store.Row{}
	if at == "" {
		if now, err = byID(ctx, st, states); err != nil {
			return nil, err
		}
	}
	var out []*pb.Document
	for _, r := range rows {
		id := store.Str(r, "id")
		d, err := documentOf(r, now[id], written[id])
		if err != nil {
			return nil, err
		}
		if d.Definition.AsOf != "" || d.Text == nil {
			continue
		}
		d.Text.Sections = slices.DeleteFunc(d.Text.Sections, func(x *pb.Section) bool {
			return slices.ContainsFunc(d.State.Reasons, func(y *pb.Reason) bool { return y.SectionId == x.Id })
		})
		out = append(out, d)
	}
	return out, nil
}

// byID reads a table by id.
func byID(ctx context.Context, st *store.Store, t *store.Table) (map[string]store.Row, error) {
	rows, err := st.Rows(ctx, t, store.Query{})
	out := make(map[string]store.Row, len(rows))
	for _, r := range rows {
		out[store.Str(r, "id")] = r
	}
	return out, err
}

// Delete deletes a document. A job that is still queued for it finds nothing to do.
func (s *Service) Delete(ctx context.Context, sc scope.Scope, id string, by *commonv1.Author) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	return st.Exclusive(acting(ctx, st, by, "deleted"), lock, func(ctx context.Context) error {
		if _, err := row(ctx, st, id); err != nil {
			return err
		}
		for _, t := range []*store.Table{documents, texts, states} {
			if _, err := st.Delete(ctx, t, expr.Eq("id", id)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Refresh has a document or one section written again now.
func (s *Service) Refresh(ctx context.Context, sc scope.Scope, id, sectionID string) (*pb.Document, error) {
	d, err := s.Get(ctx, sc, id, "")
	if err != nil {
		return nil, err
	}
	if sectionID != "" {
		if err := has(d.Definition, sectionID); err != nil {
			return nil, err
		}
		if section(d.Text, sectionID).GetOwnWords() != "" {
			return nil, fault.Invalid("a person worded this section. Give it back to argus first")
		}
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if err := s.file(ctx, st, order{Doc: id, Force: true, Section: sectionID}, time.Time{}); err != nil {
		return nil, err
	}
	return s.Get(ctx, sc, id, "")
}

// has refuses a section that a document does not have.
func has(d *pb.Definition, sectionID string) error {
	if part(d, sectionID) == nil {
		return fault.NotFound("the document has no section %s", sectionID)
	}
	return nil
}

// part finds a part of a definition, nil when there is none.
func part(d *pb.Definition, id string) *pb.SectionDefinition {
	for _, p := range partsOf(d) {
		if p.Id == id {
			return p
		}
	}
	return nil
}

// Edit puts a person's words in the place of a section, or gives the section back when there are none. The sources are
// read at once, so that the section is marked when they change after this.
func (s *Service) Edit(ctx context.Context, sc scope.Scope, id, sectionID, words string, by *commonv1.Author) (
	*pb.Document, error) {
	words = strings.TrimSpace(words)
	if tooLong(words, maxOwnWords) {
		return nil, fault.Invalid("a section has at most %d characters", maxOwnWords)
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := row(ctx, st, id)
	if err != nil {
		return nil, err
	}
	d, err := definitionOf(r)
	if err != nil {
		return nil, err
	}
	if err := has(d, sectionID); err != nil {
		return nil, err
	}
	p := part(d, sectionID)
	x := &pb.Section{Id: p.Id, Title: p.Title}
	b, reason := basis{}, "a section was given back to argus"
	if words != "" {
		if b, err = s.basisNow(ctx, d, p); err != nil {
			return nil, err
		}
		x.OwnWords, x.By, x.Writer, x.WrittenAt = words, by, byPerson, timestamppb.Now()
		reason = "a section was worded by hand"
	}
	if err := st.Exclusive(acting(ctx, st, by, reason), lock, func(ctx context.Context) error {
		return replace(ctx, st, id, x, b, spent{})
	}); err != nil {
		return nil, err
	}
	if words == "" {
		if err := s.file(ctx, st, order{Doc: id}, time.Time{}); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, sc, id, "")
}

// basisNow reads what a section rests on at this moment. Everything that was found counts as cited.
func (s *Service) basisNow(ctx context.Context, d *pb.Definition, p *pb.SectionDefinition) (basis, error) {
	want, err := asked(d, p)
	if err != nil {
		return basis{}, err
	}
	ms, err := s.Writer.Look(ctx, taskOf(d, p))
	b := basis{Asked: want, Read: map[string]string{}}
	for _, m := range ms {
		b.Read[m.key()] = m.Sum
		if m.Kind == "fact" || m.Kind == "passage" {
			b.Cited = append(b.Cited, m)
		}
	}
	return b, err
}

// spent says which refresh wrote a section, and what it cost so far.
type spent struct {
	refresh string
	usd     float64
}

// replace puts a section in the text of a document, with what it rests on. A section that says the same as before
// leaves the text as it is, so that no version is made of it. The caller holds the lock.
func replace(ctx context.Context, st *store.Store, id string, x *pb.Section, b basis,
	by spent) error {
	r, err := row(ctx, st, id)
	if err != nil {
		return err
	}
	d, err := definitionOf(r)
	if err != nil {
		return err
	}
	was, err := st.Get(ctx, texts, id)
	if err != nil {
		return err
	}
	t, err := textOf(was)
	if err != nil {
		return err
	}
	if !saysSame(section(t, x.Id), x) {
		now := &pb.Text{WrittenAt: timestamppb.Now(), SpendUsd: by.usd, RefreshId: by.refresh}
		for _, p := range partsOf(d) {
			if y := section(t, p.Id); p.Id == x.Id {
				now.Sections = append(now.Sections, x)
			} else if y != nil {
				now.Sections = append(now.Sections, y)
			}
		}
		if err := keepText(ctx, st, id, now); err != nil {
			return err
		}
	}
	return settle(ctx, st, id, x.Id, b)
}

// settle keeps what a section rests on, and that nothing of it has changed.
func settle(ctx context.Context, st *store.Store, id, sectionID string, b basis) error {
	r, err := row(ctx, st, id)
	if err != nil {
		return err
	}
	d, err := definitionOf(r)
	if err != nil {
		return err
	}
	state, err := st.Get(ctx, states, id)
	if err != nil {
		return err
	}
	bases, err := basesOf(state)
	if err != nil {
		return err
	}
	bases[sectionID] = b
	for old := range bases {
		if part(d, old) == nil {
			delete(bases, old)
		}
	}
	reasons := slices.DeleteFunc(store.List(state, "reasons"), func(v any) bool {
		m, _ := v.(map[string]any)
		return m["sectionId"] == sectionID
	})
	_, err = st.Update(ctx, states, expr.Eq("id", id), "", store.Row{"sections": store.Normalize(bases),
		"reasons": reasons, "stale": len(reasons) > 0})
	return err
}

// saysSame tells whether two versions of a section read the same, whenever they were written.
func saysSame(a, b *pb.Section) bool {
	if a == nil || b == nil {
		return a == b
	}
	a, b = proto.CloneOf(a), proto.CloneOf(b)
	a.WrittenAt, b.WrittenAt = nil, nil
	return proto.Equal(a, b)
}

// Versions lists every text of a document, newest first. What one refresh wrote section by section is one version.
func (s *Service) Versions(ctx context.Context, sc scope.Scope, id string) ([]*pb.Version, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	rows, err := st.VersionsOf(ctx, texts.Name, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		_, err := row(ctx, st, id)
		return nil, err
	}
	var out []*pb.Version
	before, last := &pb.Text{}, &pb.Text{}
	for _, r := range rows {
		t, err := textOf(store.Map(r, "data"))
		if err != nil {
			return nil, err
		}
		v := &pb.Version{At: bitemporal.Stamp(r["tx_from"]), Reason: store.Str(r, "reason"), By: store.AuthorOf(r)}
		if n := len(out) - 1; n >= 0 && t.RefreshId != "" && t.RefreshId == last.RefreshId {
			v.Reason = bothReasons(out[n].Reason, v.Reason)
			out = out[:n]
		} else {
			before = last
		}
		for _, x := range t.Sections {
			if !saysSame(section(before, x.Id), x) {
				v.Changed = append(v.Changed, x.Title)
			}
		}
		out, last = append(out, v), t
	}
	slices.Reverse(out)
	return out, nil
}

// bothReasons joins why two sections of one refresh were written. Counts that differ are left out.
func bothReasons(a, b string) string {
	if a == b || strings.Contains(a, b) {
		return a
	}
	x, _, _ := strings.Cut(a, ":")
	y, _, _ := strings.Cut(b, ":")
	if x == y {
		return x
	}
	return a + ", " + b
}

// Preview writes a document without keeping it.
func (s *Service) Preview(ctx context.Context, sc scope.Scope, m *pb.PreviewDocumentRequest) (*pb.Text, error) {
	d := m.Definition
	if d == nil {
		if m.Id == "" {
			return nil, fault.Invalid("name a document or describe one")
		}
		saved, err := s.Get(ctx, sc, m.Id, "")
		if err != nil {
			return nil, err
		}
		d = saved.Definition
	}
	d, err := checked(d)
	if err != nil {
		return nil, err
	}
	at, err := moment(m.KnownAt)
	if err != nil {
		return nil, err
	}
	if m.AsOf != "" {
		if d.AsOf, err = bitemporal.NormTime(m.AsOf); err != nil {
			return nil, fault.Invalid("%s", err.Error())
		}
	}
	ctx = store.Live(scope.With(ctx, sc))
	out := &pb.Text{WrittenAt: timestamppb.Now()}
	for _, p := range partsOf(d) {
		t := taskOf(d, p)
		t.KnownAt, t.Budget = at, t.Budget-out.SpendUsd
		t.UseModel = t.UseModel && t.Budget > 0
		x, err := s.Writer.Write(ctx, t)
		if err != nil {
			return nil, errors.Join(err, ctx.Err())
		}
		out.Sections = append(out.Sections, finished(x, p))
		out.SpendUsd += x.SpendUSD
	}
	return out, nil
}

// finished is a draft as a section of the text.
func finished(x *Draft, p *pb.SectionDefinition) *pb.Section {
	out := x.Section
	out.Id, out.Title, out.WrittenAt = p.Id, p.Title, timestamppb.Now()
	if x.Failed != "" {
		out.Note = strings.TrimSpace("Written by rules, because the model gave no text: " + x.Failed + ". " + out.Note)
	}
	return out
}

// What happens to the words of documents when a source is deleted. What rested only on it leaves the current text at
// once. When the source is purged, the sections that quoted it lose their words in every version too, and its words
// leave the marks and reasons that are kept to compare the sections with their sources.

// docsOf are the documents that a section quotes.
func docsOf(x *pb.Section) []any {
	out := []any{}
	for _, s := range x.Sources {
		for _, q := range s.Quotes {
			if !slices.Contains(out, any(q.DocId)) {
				out = append(out, q.DocId)
			}
		}
	}
	return out
}

// strip takes the deleted sources out of a section, with the statements that rest on them, and tells whether there
// were any. Sources that other documents carry too only lose the quote.
func strip(x *pb.Section, gone map[string]bool) bool {
	without := map[int32]bool{}
	found := false
	x.Sources = slices.DeleteFunc(x.Sources, func(s *pb.Source) bool {
		had := len(s.Quotes)
		s.Quotes = slices.DeleteFunc(s.Quotes, func(q *pb.Quote) bool { return gone[q.DocId] })
		found = found || len(s.Quotes) < had
		if had > 0 && len(s.Quotes) == 0 {
			without[s.N] = true
		}
		return without[s.N]
	})
	x.Statements = slices.DeleteFunc(x.Statements, func(s *askv1.Statement) bool {
		return slices.ContainsFunc(s.Citations, func(n int32) bool { return without[n] })
	})
	if len(without) > 0 {
		x.Note = "A part of this section left with a source that was deleted."
	}
	return found
}

// Gone settles the deletion of sources in a scope, and remembers them for the sections that are being written.
func (s *Service) Gone(ctx context.Context, sc scope.Scope, docs []string, purged bool) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil || len(docs) == 0 {
		return err
	}
	gone := map[string]bool{}
	for _, d := range docs {
		gone[d] = true
	}
	if err := st.Exclusive(acting(ctx, st, argus, "a source was deleted"), lock, func(ctx context.Context) error {
		if _, err := st.Delete(ctx, removed, expr.In("id", docs...)); err != nil {
			return err
		}
		rows := make([]store.Row, 0, len(gone))
		for d := range gone {
			rows = append(rows, store.Row{"id": d})
		}
		if err := st.InsertMany(ctx, removed, rows); err != nil {
			return err
		}
		if purged {
			if err := eraseStates(ctx, st, gone); err != nil {
				return err
			}
		}
		return stripAll(ctx, st, gone)
	}); err != nil || !purged {
		return err
	}
	return erasePast(ctx, st, gone)
}

// stripAll takes deleted sources out of every current text.
func stripAll(ctx context.Context, st *store.Store, gone map[string]bool) error {
	rows, err := st.Rows(ctx, texts, store.Query{})
	if err != nil {
		return err
	}
	for _, r := range rows {
		t, err := textOf(r)
		if err != nil {
			return err
		}
		found := false
		for _, x := range t.Sections {
			found = strip(x, gone) || found
		}
		if !found {
			continue
		}
		t.RefreshId = ""
		if err := keepText(ctx, st, store.Str(r, "id"), t); err != nil {
			return err
		}
	}
	return nil
}

// purgedText stands for the words of a source that were erased.
const purgedText = "a source that was deleted"

// rests tells whether words may come from deleted documents only. Those whose documents are not known may.
func rests(docs []string, gone map[string]bool) bool {
	return !slices.ContainsFunc(docs, func(d string) bool { return !gone[d] })
}

// forget takes the words out of a mark that rests on deleted documents. What was made from facts names only some of the
// documents behind it, so it always loses its words.
func (m *Mark) forget(gone map[string]bool) {
	if m.made() || rests(m.Docs, gone) {
		m.Text = purgedText
	}
}

// eraseStates takes the words of purged sources out of what is kept about the sections: the sources they cite and the
// reasons why they are out of date. That a source is gone still shows.
func eraseStates(ctx context.Context, st *store.Store, gone map[string]bool) error {
	rows, err := st.Rows(ctx, states, store.Query{})
	if err != nil {
		return err
	}
	for _, r := range rows {
		bases, err := basesOf(r)
		if err != nil {
			return err
		}
		for _, b := range bases {
			for i := range b.Cited {
				b.Cited[i].forget(gone)
			}
		}
		reasons := store.List(r, "reasons")
		for _, v := range reasons {
			x, _ := v.(map[string]any)
			m := Mark{Kind: store.Str(x, "kind"), Docs: store.Strings(x, "docs")}
			if m.forget(gone); m.Text != "" {
				x["text"] = m.Text
			}
		}
		if _, err := st.Update(ctx, states, expr.Eq("id", store.Str(r, "id")), "", store.Row{
			"sections": store.Normalize(bases), "reasons": reasons}); err != nil {
			return err
		}
	}
	return nil
}

// erasePast takes the words out of the sections of earlier versions that quote purged sources.
func erasePast(ctx context.Context, st *store.Store, gone map[string]bool) error {
	var broken error
	_, err := st.Redact(ctx, expr.Eq("kind", texts.Name), func(_ string, data map[string]any) (map[string]any,
		[]string) {
		t := &pb.Text{}
		if err := store.FromJSON(data["body"], t); err != nil {
			broken = err
			return data, nil
		}
		found := false
		for i, x := range t.Sections {
			if !strip(proto.CloneOf(x), gone) {
				continue
			}
			found = true
			t.Sections[i] = &pb.Section{Id: x.Id, Title: x.Title, Writer: x.Writer, Model: x.Model,
				WrittenAt: x.WrittenAt, Erased: true, OwnWords: x.OwnWords, By: x.By}
		}
		if found {
			body, err := store.ToJSON(t)
			if err != nil {
				broken = err
				return data, nil
			}
			data["body"] = body
		}
		return data, nil
	})
	if err == nil {
		err = broken
	}
	return err
}

// Returned forgets that sources were deleted, because they are there again.
func (s *Service) Returned(ctx context.Context, sc scope.Scope, docs []string) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil || len(docs) == 0 {
		return err
	}
	_, err = st.Delete(ctx, removed, expr.In("id", docs...))
	return err
}

// LiveDocsService over the domain.

// Handler serves the domain.
type Handler struct {
	S *Service
}

var _ livedocsv1connect.LiveDocsServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return livedocsv1connect.NewLiveDocsServiceHandler(h, opts...)
}

// PutDocument makes or changes a document.
func (h *Handler) PutDocument(ctx context.Context, r *connect.Request[pb.PutDocumentRequest]) (
	*connect.Response[pb.Document], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PutDocumentRequest) (*pb.Document, error) {
		return h.S.Put(ctx, sc, m.Id, m.Definition, rpc.By(ctx, m.Author))
	})
}

// GetDocument reads a document.
func (h *Handler) GetDocument(ctx context.Context, r *connect.Request[pb.GetDocumentRequest]) (
	*connect.Response[pb.Document], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.GetDocumentRequest) (*pb.Document, error) {
		return h.S.Get(ctx, sc, m.Id, m.KnownAt)
	})
}

// ListDocuments lists the documents.
func (h *Handler) ListDocuments(ctx context.Context, r *connect.Request[pb.ListDocumentsRequest]) (
	*connect.Response[pb.ListDocumentsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, _ *pb.ListDocumentsRequest) (
		*pb.ListDocumentsResponse, error) {
		ds, err := h.S.List(ctx, sc)
		return &pb.ListDocumentsResponse{Documents: ds}, err
	})
}

// DeleteDocument deletes a document.
func (h *Handler) DeleteDocument(ctx context.Context, r *connect.Request[pb.DeleteDocumentRequest]) (
	*connect.Response[pb.DeleteDocumentResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.DeleteDocumentRequest) (
		*pb.DeleteDocumentResponse, error) {
		return &pb.DeleteDocumentResponse{}, h.S.Delete(ctx, sc, m.Id, rpc.By(ctx, m.Author))
	})
}

// RefreshDocument has a document written again.
func (h *Handler) RefreshDocument(ctx context.Context, r *connect.Request[pb.RefreshDocumentRequest]) (
	*connect.Response[pb.Document], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.RefreshDocumentRequest) (*pb.Document, error) {
		return h.S.Refresh(ctx, sc, m.Id, m.SectionId)
	})
}

// EditSection puts a person's words in the place of a section.
func (h *Handler) EditSection(ctx context.Context, r *connect.Request[pb.EditSectionRequest]) (
	*connect.Response[pb.Document], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.EditSectionRequest) (*pb.Document, error) {
		return h.S.Edit(ctx, sc, m.Id, m.SectionId, m.OwnWords, rpc.By(ctx, m.Author))
	})
}

// ListVersions lists the texts of a document.
func (h *Handler) ListVersions(ctx context.Context, r *connect.Request[pb.ListVersionsRequest]) (
	*connect.Response[pb.ListVersionsResponse], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.ListVersionsRequest) (
		*pb.ListVersionsResponse, error) {
		vs, err := h.S.Versions(ctx, sc, m.Id)
		return &pb.ListVersionsResponse{Versions: vs}, err
	})
}

// PreviewDocument writes a document without keeping it.
func (h *Handler) PreviewDocument(ctx context.Context, r *connect.Request[pb.PreviewDocumentRequest]) (
	*connect.Response[pb.Text], error) {
	return rpc.Answer(ctx, r, r.Msg.Scope, func(sc scope.Scope, m *pb.PreviewDocumentRequest) (*pb.Text, error) {
		return h.S.Preview(ctx, sc, m)
	})
}

// ListTemplates lists descriptions to start from.
func (h *Handler) ListTemplates(context.Context, *connect.Request[pb.ListTemplatesRequest]) (
	*connect.Response[pb.ListTemplatesResponse], error) {
	return connect.NewResponse(&pb.ListTemplatesResponse{Templates: templates()}), nil
}

// Keeping documents current. A write to the graph files one check per scope and window, however many writes there are.
// The check compares the sources of every section with those it was written from, marks the document, and files the
// writing when the document wants that. A document is written by one job at a time, the one that holds its turn.

const (
	// CheckKind is the kind of the jobs that look for what changed.
	CheckKind = "livedocs.check"
	// WriteKind is the kind of the jobs that write one document.
	WriteKind = "livedocs.write"

	// window is how long changes are collected before a check looks at them together.
	window = 30 * time.Second
	// lost is how long a document may be in the works before its job counts as lost.
	lost = time.Hour

	ready   = "ready"
	waiting = "waiting"
	writing = "writing"
	failed  = "failed"

	maxReasons = 20 // of one section
)

// The ways a source can differ from what was read.
const (
	isNew     = "new"
	isChanged = "changed"
	isGone    = "gone"
)

// order is what a writing job is asked for. Turn is the job's right to write.
type order struct {
	Doc     string `json:"doc"`
	Turn    string `json:"turn"`
	Force   bool   `json:"force,omitempty"`   // also what did not change
	Section string `json:"section,omitempty"` // only this one
}

// Changed files a check of a scope after something in it changed. It costs next to nothing when it is called again in
// the same window, and one small read when the scope has no documents.
func (s *Service) Changed(ctx context.Context, sc scope.Scope) error {
	return s.fileCheck(ctx, sc, time.Now().UnixNano()/int64(window)+1, false)
}

// fileCheck files a check at the end of a window, once per window.
func (s *Service) fileCheck(ctx context.Context, sc scope.Scope, end int64, known bool) error {
	s.mu.Lock()
	done := s.filed[sc] >= end
	s.mu.Unlock()
	if done {
		return nil
	}
	if !known {
		c, st, err := s.Home.In(ctx, sc)
		if err != nil {
			return err
		}
		n, err := st.Count(c, documents, nil)
		if err != nil {
			return err
		}
		known = n > 0
	}
	if known {
		if err := jobs.Once(ctx, s.Jobs, sc, jobs.Job{Kind: CheckKind, DedupeKey: strconv.FormatInt(end, 10),
			RunAfter: time.Unix(0, end*int64(window))}); err != nil {
			return err
		}
		s.mu.Lock()
		if s.filed == nil {
			s.filed = map[scope.Scope]int64{}
		}
		s.filed[sc] = max(s.filed[sc], end)
		s.mu.Unlock()
	}
	return nil
}

// newDay files a check when a document that somebody reads was last checked before today. Facts end and begin by
// themselves as days pass, and no write tells of it.
func (s *Service) newDay(ctx context.Context, rows []store.Row) error {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for _, r := range rows {
		last := bitemporal.Moment(r["checked_at"])
		if t := bitemporal.Moment(r["written_at"]); t.After(last) {
			last = t
		}
		if !last.IsZero() && last.Before(today) {
			return s.fileCheck(ctx, scope.Of(ctx), time.Now().UnixNano()/int64(window)+1, true)
		}
	}
	return nil
}

// Check is the handler of livedocs.check jobs. A document that is being written is looked at again later.
func (s *Service) Check(ctx context.Context, j jobs.Job) (_ json.RawMessage, err error) {
	ctx, done := telemetry.Work(ctx, "livedocs", "check")
	defer func() { done(err) }()
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, documents, store.Query{Order: []expr.Order{expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	busy := false
	var failures []error
	for _, r := range rows {
		b, err := s.checkOne(ctx, st, r)
		busy = busy || b
		if err != nil {
			failures = append(failures, fmt.Errorf("live document %s: %w", store.Str(r, "id"), err))
		}
	}
	if busy {
		failures = append(failures, s.fileCheck(ctx, j.Scope, time.Now().UnixNano()/int64(window)+2, true))
	}
	return nil, errors.Join(failures...)
}

// kept is what is stored about the text of one document.
type kept struct {
	state store.Row // nil for a document that is gone
	text  *pb.Text
	bases map[string]basis
}

// keptOf reads the state, the text and what each section rests on.
func keptOf(ctx context.Context, st *store.Store, id string) (*kept, error) {
	state, err := st.Get(ctx, states, id)
	if err != nil {
		return nil, err
	}
	bases, err := basesOf(state)
	if err != nil {
		return nil, err
	}
	row, err := st.Get(ctx, texts, id)
	if err != nil {
		return nil, err
	}
	text, err := textOf(row)
	return &kept{state: state, text: text, bases: bases}, err
}

// recently tells whether the document got a status a short while ago, so that somebody still works on it.
func (k *kept) recently(status string) bool {
	return store.Str(k.state, "status") == status && time.Since(bitemporal.Moment(k.state["since"])) < lost
}

// checkOne looks for what changed for one document, keeps it, and files the writing. It tells whether the document is
// in the works.
func (s *Service) checkOne(ctx context.Context, st *store.Store, r store.Row) (bool, error) {
	id := store.Str(r, "id")
	k, err := keptOf(ctx, st, id)
	if err != nil || k.state == nil {
		return false, err
	}
	if k.recently(writing) {
		return true, nil
	}
	d, err := definitionOf(r)
	if err != nil {
		return false, err
	}
	reasons, write, err := s.reasons(ctx, d, k)
	if err != nil {
		return false, err
	}
	n, err := st.Update(ctx, states, expr.And(expr.Eq("id", id), expr.Ne("status", writing)), "", store.Row{
		"checked_at": store.Now(), "stale": len(reasons) > 0, "reasons": reasons})
	if err != nil || n == 0 {
		return err == nil, err
	}
	if !write || d.Refresh == pb.RefreshMode_REFRESH_MODE_MANUAL || k.recently(waiting) {
		return false, nil
	}
	return false, s.file(ctx, st, order{Doc: id}, notBefore(d, k.text, bitemporal.Moment(k.state["since"])))
}

// reasons are what changed for each section, as it is stored, and whether argus has a section to write again.
func (s *Service) reasons(ctx context.Context, d *pb.Definition, k *kept) (all []any, write bool, err error) {
	all = []any{}
	for _, p := range partsOf(d) {
		x := section(k.text, p.Id)
		if x == nil {
			continue
		}
		found, err := s.differences(ctx, taskOf(d, p), k.bases[p.Id])
		if err != nil {
			return nil, false, err
		}
		write = write || len(found) > 0 && x.OwnWords == ""
		for _, f := range found[:min(len(found), maxReasons)] {
			all = append(all, store.Normalize(map[string]any{"sectionId": p.Id, "change": f.change, "kind": f.Kind,
				"id": f.ID, "text": f.Text, "docs": f.Docs}))
		}
	}
	return all, write, nil
}

// notBefore is when a refresh that a change starts may run. Only a model costs something, so only a text by a model
// waits.
func notBefore(d *pb.Definition, t *pb.Text, last time.Time) time.Time {
	wait := time.Duration(d.MinMinutes) * time.Minute
	if wait == 0 {
		for _, x := range t.Sections {
			if x.Writer == byModel {
				wait = standardWait * time.Minute
			}
		}
	}
	return last.Add(wait)
}

// difference is a source that is not as it was read, and how it differs.
type difference struct {
	change string
	Mark
}

// comparison sets the sources of a section now against those it was written from.
type comparison struct {
	b     basis
	cited map[string]bool
	seen  map[string]bool
	out   []difference
}

// see compares one source. A summary or an inference counts only when the section cites it: it is made of facts, and
// those are compared themselves.
func (c *comparison) see(m Mark) {
	if c.seen[m.key()] {
		return
	}
	c.seen[m.key()] = true
	was, had := c.b.Read[m.key()]
	switch {
	case had && was == m.Sum, m.made() && !c.cited[m.key()]:
	case had:
		c.add(isChanged, m)
	default:
		c.add(isNew, m)
	}
}

// add notes a difference.
func (c *comparison) add(change string, m Mark) {
	c.out = append(c.out, difference{change, m})
}

// differences are the sources of a section that are new, changed or gone since it was written. Cited sources that the
// look did not find again are asked for by their id.
func (s *Service) differences(ctx context.Context, t Task, b basis) ([]difference, error) {
	now, err := s.Writer.Look(ctx, t)
	if err != nil {
		return nil, err
	}
	c := &comparison{b: b, cited: map[string]bool{}, seen: map[string]bool{}}
	for _, m := range b.Cited {
		c.cited[m.key()] = true
	}
	for _, m := range now {
		c.see(m)
	}
	var rest []Mark
	for _, m := range b.Cited {
		if !c.seen[m.key()] && !m.made() {
			rest = append(rest, m)
		}
	}
	if len(rest) == 0 {
		return c.out, nil
	}
	stand, err := s.Writer.Standing(ctx, t, rest)
	if err != nil {
		return nil, err
	}
	for _, m := range stand {
		c.see(m)
	}
	for _, m := range rest {
		if !c.seen[m.key()] {
			c.add(isGone, m)
		}
	}
	return c.out, nil
}

// file queues the writing of a document, not before a time. An order that waits already is replaced. One that is being
// carried out is told that it has to look again.
func (s *Service) file(ctx context.Context, st *store.Store, o order, after time.Time) error {
	o.Turn = textutil.NewID("turn")
	free := expr.Or(expr.Ne("status", writing), expr.Lt("since", time.Now().Add(-lost).UTC().Format(time.RFC3339Nano)))
	n, err := st.Update(ctx, states, expr.And(expr.Eq("id", o.Doc), free), "", store.Row{"status": waiting,
		"since": store.Now(), "turn": o.Turn, "again": false})
	if err != nil {
		return err
	}
	if n == 0 {
		_, err := st.Update(ctx, states, expr.Eq("id", o.Doc), "", store.Row{"again": true})
		return err
	}
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	j := jobs.Job{Kind: WriteKind, Payload: b, DedupeKey: o.Turn}
	if after.After(time.Now()) {
		j.RunAfter = after
	}
	if _, err = s.Jobs.Enqueue(ctx, st.Scope(), j); err != nil {
		_, undone := st.Update(context.WithoutCancel(ctx), states, expr.And(expr.Eq("id", o.Doc),
			expr.Eq("turn", o.Turn)), "", store.Row{"status": failed, "note": "the document could not be queued"})
		return errors.Join(err, undone)
	}
	return nil
}

// Handle is the handler of livedocs.write jobs. A job whose turn has passed does nothing.
func (s *Service) Handle(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var o order
	if err := json.Unmarshal(j.Payload, &o); err != nil {
		return nil, jobs.Fatal(err)
	}
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	mine := expr.And(expr.Eq("id", o.Doc), expr.Eq("turn", o.Turn))
	begun := store.Row{"status": writing, "since": store.Now()}
	if j.Attempts <= 1 {
		begun["spend_usd"] = 0.0
	}
	n, err := st.Update(ctx, states, mine, "", begun)
	if err != nil || n == 0 {
		return nil, err
	}
	w := &work{s: s, st: st, order: o, last: j.Attempts >= j.MaxAttempts, mine: mine}
	if w.err = kset.Known(ctx); w.err == nil {
		w.err = w.all(ctx)
	}
	return nil, w.end(ctx)
}

// work is the writing of one document.
type work struct {
	s     *Service
	st    *store.Store
	order order
	style string // the mark of what people say about how documents read
	last  bool   // no further try follows
	mine  expr.Expr
	spent float64 // what this refresh has cost, the tries before this one included
	wrote int
	notes []string // why sections keep their old text
	err   error
}

// all writes the sections that need it.
func (w *work) all(ctx context.Context) error {
	r, err := w.st.Get(ctx, documents, w.order.Doc)
	if err != nil || r == nil {
		return err
	}
	d, err := definitionOf(r)
	if err != nil {
		return err
	}
	state, err := w.st.Get(ctx, states, w.order.Doc)
	if err != nil {
		return err
	}
	w.spent = store.Float(state, "spend_usd")
	w.style = styleOf(ctx, d)
	for _, p := range partsOf(d) {
		if w.order.Section != "" && w.order.Section != p.Id {
			continue
		}
		if err := w.one(ctx, d, p); err != nil {
			return err
		}
	}
	return nil
}

// one writes a section when it was never written, asks for something else now, or rests on something that changed.
func (w *work) one(ctx context.Context, d *pb.Definition, p *pb.SectionDefinition) (err error) {
	ctx, done := telemetry.Work(ctx, "livedocs", "section")
	defer func() { done(err) }()
	k, err := keptOf(ctx, w.st, w.order.Doc)
	if err != nil {
		return err
	}
	was, b := section(k.text, p.Id), k.bases[p.Id]
	if was.GetOwnWords() != "" {
		return nil
	}
	want, err := asked(d, p)
	if err != nil {
		return err
	}
	t := taskOf(d, p)
	why, err := w.why(ctx, t, was, b, want)
	if err != nil {
		return err
	}
	if why == "" {
		return w.st.Exclusive(ctx, lock, func(ctx context.Context) error {
			return settle(ctx, w.st, w.order.Doc, p.Id, b)
		})
	}
	if b.Style == w.style {
		t.Before = wordsOf(was)
	}
	return w.write(ctx, t, p, want, why, was.GetWriter() == byModel && b.Asked == want)
}

// write has a section written and saves it. When the model fails or the budget is used up, the old text stands if it
// still fits what is asked. A failure that passes is tried again as long as there is budget for it.
func (w *work) write(ctx context.Context, t Task, p *pb.SectionDefinition, want, why string, stands bool) error {
	t.Budget -= w.spent
	if stands && t.UseModel && t.Budget <= 0 {
		w.keep("the budget of this refresh is used up")
		return nil
	}
	t.UseModel = t.UseModel && t.Budget > 0
	got, err := w.s.Writer.Write(ctx, t)
	if err != nil {
		return err
	}
	w.spent += got.SpendUSD
	if got.Failed != "" && got.Passing && !w.last && got.SpendUSD < t.Budget {
		return errors.New(got.Failed)
	}
	if got.Failed != "" && stands {
		w.keep(got.Failed)
		return nil
	}
	return w.save(ctx, p, got, want, why)
}

// keep leaves a section as it is, and notes why.
func (w *work) keep(why string) {
	telemetry.Count("argus.livedocs.sections", 1, map[string]string{"writer": byModel, "outcome": "kept"})
	w.notes = append(w.notes, why)
}

// why says why a section is to be written, and is empty when it is not. One that an earlier try of this refresh wrote
// is not written again only because it was asked for.
func (w *work) why(ctx context.Context, t Task, was *pb.Section, b basis, want string) (string, error) {
	switch {
	case was == nil || b.Asked == "":
		return "first written", nil
	case b.Asked != want:
		return "described differently", nil
	case was.Writer == byModel && b.Style != w.style:
		return "the guidance changed", nil
	case w.order.Force && b.Turn != w.order.Turn:
		return "refreshed by hand", nil
	}
	found, err := w.s.differences(ctx, t, b)
	if err != nil || len(found) == 0 {
		return "", err
	}
	return becauseOf(found), nil
}

// becauseOf words what started a refresh.
func becauseOf(ds []difference) string {
	n := map[string]int{}
	for _, d := range ds {
		n[d.change]++
	}
	var out []string
	for _, k := range []string{isNew, isChanged, isGone} {
		if n[k] > 0 {
			out = append(out, fmt.Sprintf("%d %s", n[k], k))
		}
	}
	return "its sources changed: " + strings.Join(out, ", ")
}

// wordsOf is a section as plain text, for the model that writes it again.
func wordsOf(x *pb.Section) string {
	var out []string
	for _, s := range x.GetStatements() {
		out = append(out, s.Text)
	}
	return strings.Join(out, "\n")
}

// save keeps a written section, unless a person changed the section or its description meanwhile, and then the
// document is looked at again.
func (w *work) save(ctx context.Context, p *pb.SectionDefinition, got *Draft, want, why string) error {
	x := finished(got, p)
	b := basis{Asked: want, Style: w.style, Read: map[string]string{}, Cited: citedIn(x, got.Read),
		Turn: w.order.Turn}
	for _, m := range got.Read {
		b.Read[m.key()] = m.Sum
	}
	saved := false
	err := w.st.Exclusive(acting(ctx, w.st, argus, why), lock, func(ctx context.Context) error {
		state, err := w.st.Rows(ctx, states, store.Query{Where: w.mine})
		if err != nil || len(state) == 0 {
			return err
		}
		if stale, err := w.passed(ctx, p.Id, want); err != nil || stale {
			return err
		}
		gone, err := w.st.Rows(ctx, removed, store.Query{Where: expr.In("id", docsOf(x)...)})
		if err != nil {
			return err
		}
		if len(gone) > 0 {
			ids := map[string]bool{}
			for _, g := range gone {
				ids[store.Str(g, "id")] = true
			}
			strip(x, ids)
			for i := range b.Cited {
				b.Cited[i].forget(ids)
			}
		}
		saved = true
		if _, err := w.st.Update(ctx, states, w.mine, "", store.Row{"spend_usd": w.spent}); err != nil {
			return err
		}
		return replace(ctx, w.st, w.order.Doc, x, b, spent{w.order.Turn, w.spent})
	})
	if err != nil {
		return err
	}
	if saved {
		w.wrote++
		telemetry.Count("argus.livedocs.sections", 1, map[string]string{"writer": x.Writer, "outcome": "written"})
	}
	return nil
}

// passed tells whether a section is a person's by now, or asks for something else than what was written.
func (w *work) passed(ctx context.Context, id, want string) (bool, error) {
	r, err := w.st.Get(ctx, documents, w.order.Doc)
	if err != nil || r == nil {
		return true, err
	}
	d, err := definitionOf(r)
	if err != nil {
		return true, err
	}
	p := part(d, id)
	if p == nil {
		return true, nil
	}
	now, err := asked(d, p)
	if err != nil || now != want {
		return true, err
	}
	row, err := w.st.Get(ctx, texts, w.order.Doc)
	if err != nil {
		return true, err
	}
	t, err := textOf(row)
	return section(t, id).GetOwnWords() != "", err
}

// citedIn are the marks of the sources a section cites.
func citedIn(x *pb.Section, read []Mark) []Mark {
	cited := map[string]bool{}
	for _, s := range x.Sources {
		cited[s.Kind+":"+s.Id] = true
	}
	var out []Mark
	for _, m := range read {
		if cited[m.key()] {
			out = append(out, m)
			delete(cited, m.key())
		}
	}
	return out
}

// end gives the turn back and says how it went. A document that changed meanwhile is filed again. A try that failed
// before it knew what the ones before it had spent leaves that as it is.
func (w *work) end(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	to := store.Row{"status": ready, "note": nil, "since": store.Now()}
	if w.spent > 0 {
		to["spend_usd"] = w.spent
	}
	if w.wrote > 0 {
		to["written_at"] = store.Now()
	}
	switch {
	case w.err != nil && !w.last:
		to["status"], to["note"] = waiting, "The last try did not work and is repeated soon."
	case w.err != nil:
		slog.ErrorContext(ctx, "a live document could not be written", "document", w.order.Doc, "error", w.err)
		to["status"], to["note"] = failed, "The document could not be written, because something failed on our side."
	case len(w.notes) > 0:
		to["status"], to["note"] = failed, "The old text stands, because the model gave no new one: "+w.notes[0]
	}
	state, err := w.st.Get(ctx, states, w.order.Doc)
	if err != nil {
		return errors.Join(w.err, err)
	}
	if _, err := w.st.Update(ctx, states, w.mine, "", to); err != nil {
		return errors.Join(w.err, err)
	}
	if store.Bool(state, "again") && store.Str(state, "turn") == w.order.Turn && (w.err == nil || w.last) {
		return w.s.file(ctx, w.st, order{Doc: w.order.Doc}, time.Time{})
	}
	if w.last {
		return nil
	}
	return w.err
}

// The tables of the livedocs schema, as the store reads and versions them.

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema is the Postgres schema of the domain.
const Schema = "livedocs"

// Migrations returns what makes the tables of the schema.
func Migrations() []fs.FS {
	return store.Migrations(migrationFiles, Tables...)
}

// documents are what people describe. The body is the Definition message.
var documents = &store.Table{Name: "documents", IDPrefix: "ldo", Columns: store.Cols("id", store.Text,
	"name", store.Text, "body", store.JSON, "author_kind", store.Text, "author", store.Text,
	"created_at", store.Stamp)}

// texts are what was written, one row per document under the document's id. The body is the Text message.
var texts = &store.Table{Name: "texts", Columns: store.Cols("id", store.Text, "body", store.JSON,
	"created_at", store.Stamp)}

// states say what is being done with a document and what its sections rest on, under the document's id.
var states = &store.Table{Name: "states", Unversioned: true, Columns: store.Cols("id", store.Text,
	"status", store.Text, "since", store.Stamp, "turn", store.Text, "again", store.Boolean, "stale", store.Boolean,
	"reasons", store.JSON, "sections", store.JSON, "note", store.Text, "checked_at", store.Stamp,
	"written_at", store.Stamp, "spend_usd", store.Real)}

// removed are the deleted sources, under their document ids.
var removed = &store.Table{Name: "removed_sources", Unversioned: true, Columns: store.Cols("id", store.Text,
	"created_at", store.Stamp)}

// Tables lists every table of the schema.
var Tables = []*store.Table{documents, texts, states, removed}

// Descriptions to start a new document from, one JSON file each.

//go:embed templates/*.json
var templateFiles embed.FS

// readTemplates reads the files once, in the order of their names.
var readTemplates = sync.OnceValue(func() []*pb.Template {
	names, err := fs.Glob(templateFiles, "templates/*.json")
	if err != nil {
		panic(err)
	}
	out := make([]*pb.Template, len(names))
	for i, n := range names {
		b, err := templateFiles.ReadFile(n)
		if err != nil {
			panic(err)
		}
		out[i] = &pb.Template{}
		if err := protojson.Unmarshal(b, out[i]); err != nil {
			panic(n + ": " + err.Error())
		}
		out[i].Id = strings.TrimLeft(strings.TrimSuffix(path.Base(n), ".json"), "0123456789-")
	}
	return out
})

// templates are copies of the templates, for a caller to change.
func templates() []*pb.Template {
	var out []*pb.Template
	for _, t := range readTemplates() {
		out = append(out, proto.CloneOf(t))
	}
	return out
}
