// Documents: making, reading (now and as they were), changing and deleting them, and a person's own words in the place
// of a section.

package livedocs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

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
