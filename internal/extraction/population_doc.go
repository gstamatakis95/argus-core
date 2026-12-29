// population of one document: types per name, facts mapped to the schema, entities resolved (typed mentions
// first, then names typed only through a property signature), mentions recorded, then each fact asserted.

package extraction

import (
	"context"
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// planned is a fact mapped to the schema, waiting for its entities.
type planned struct {
	f       *RawFact
	sk, ok  string
	pid     string
	inv     bool
	how     string
	literal string
	hasLit  bool
}

// docState is what population knows about the names of one document.
type docState struct {
	pp      *population
	types   map[string]map[string]int
	surface map[string]string
	said    map[string]bool // names whose class the text itself gives, not only the label of a speaker
}

// docType is the class a name has in the document: its most counted leaf class, else the class of a known
// entity with the name.
func (s *docState) docType(k string) string {
	c := s.types[k]
	if len(c) == 0 {
		for _, e := range s.pp.entIx[k] {
			if e.status == "active" {
				return e.class
			}
		}
		return ""
	}
	anc := strset{}
	for cid := range c {
		for _, a := range s.pp.o.Ancestors(cid) {
			anc[a] = true
		}
	}
	leaf := map[string]int{}
	for cid, n := range c {
		if !anc[cid] {
			leaf[cid] = n
		}
	}
	if len(leaf) == 0 {
		leaf = c
	}
	return sortedTypes(leaf)[0]
}

// tally counts a class for a name.
func tally(m map[string]map[string]int, k, cid string) {
	if m[k] == nil {
		m[k] = map[string]int{}
	}
	m[k][cid]++
}

// onBranch tells whether a class is above or below one that the text gives a name.
func (s *docState) onBranch(k, cid string) bool {
	for c := range s.types[k] {
		if s.pp.o.IsA(c, cid) || s.pp.o.IsA(cid, c) {
			return true
		}
	}
	return false
}

// setSurface remembers the first wording of a name.
func (s *docState) setSurface(k, text string) {
	if _, ok := s.surface[k]; !ok {
		s.surface[k] = text
	}
}

// unmap records something the ontology has no class or property for.
func (pp *population) unmap(docID, kind, label, context string) {
	pp.unmapped = append(pp.unmapped, store.Row{"doc_id": docID, "kind": kind, "label": label, "context": context})
}

// document plans what one document's extraction adds to the knowledge base: it asks the backend what it has to and
// lines up the writes, and writes nothing itself.
func (pp *population) document(ctx context.Context, dx *DocExtraction) error {
	tidyRefs([]*DocExtraction{dx}, func(word string) bool { return pp.mapClass(word) != "" })
	s := &docState{pp: pp, types: map[string]map[string]int{}, surface: map[string]string{}, said: map[string]bool{}}
	pp.typesOf(dx, s)
	plans, inferred := pp.plan(ctx, dx, s)
	if pp.failure != nil {
		return pp.failure
	}
	entOf, err := pp.resolveAll(ctx, s, plans, inferred)
	if err != nil {
		return err
	}
	pp.inferred = map[string]bool{}
	for k := range inferred {
		if s.docType(k) == "" || len(s.types[k]) == 0 {
			pp.inferred[k] = true
		}
	}
	pp.mentions(dx, entOf)
	for _, pl := range plans {
		sid, oid, ok := pl.ends(entOf)
		if !ok {
			pp.inc("unresolved_facts", 1)
			continue
		}
		ti := pp.inferred[pl.sk] || (pl.ok != "" && pp.inferred[pl.ok])
		if err := pp.assert(ctx, dx, pl, sid, oid, ti); err != nil {
			return err
		}
	}
	return nil
}

// ends are the entities a planned fact goes from and to, false when one of them was not found.
func (pl planned) ends(entOf map[string]string) (string, string, bool) {
	sid, oid := entOf[pl.sk], ""
	if pl.ok != "" {
		oid = entOf[pl.ok]
	}
	if pl.inv {
		sid, oid = oid, sid
	}
	return sid, oid, sid != "" && (pl.ok == "" || oid != "")
}

// typesOf counts the classes each name is given in the document. What the text says of a name counts before the label
// of a speaker, which often gets a type that only says that somebody spoke. A class from a label still counts when it
// is on one branch with what the text says, since it may be the more specific one.
func (pp *population) typesOf(dx *DocExtraction, s *docState) {
	labels := map[string]map[string]int{}
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		s.setSurface(textutil.EntityKey(m.Text), m.Text)
		if cid := pp.mapClass(m.TypeLabel); cid != "" && m.Speaker {
			tally(labels, textutil.EntityKey(m.Text), cid)
		} else if cid != "" {
			tally(s.types, textutil.EntityKey(m.Text), cid)
		} else if m.TypeLabel != "" {
			pp.unmap(dx.DocID, "class", m.TypeLabel, m.Text)
		}
	}
	for _, f := range dx.Facts {
		for _, nt := range [][2]string{{f.Subject, f.SubjectType}, {f.Object, f.ObjectType}} {
			if nt[0] == "" {
				continue
			}
			s.setSurface(textutil.EntityKey(nt[0]), nt[0])
			if cid := pp.mapClass(nt[1]); cid != "" && len(s.types[textutil.EntityKey(nt[0])]) == 0 {
				tally(s.types, textutil.EntityKey(nt[0]), cid)
			}
		}
	}
	s.addLabels(labels)
}

// addLabels adds the classes that speakers' labels give, without those that are on another branch than what the text
// says of the same name.
func (s *docState) addLabels(labels map[string]map[string]int) {
	for k := range s.types {
		s.said[k] = true
	}
	for k, read := range labels {
		for cid := range read {
			if s.said[k] && !s.onBranch(k, cid) {
				delete(read, cid)
			}
		}
		if s.types[k] == nil {
			s.types[k] = map[string]int{}
		}
		for cid, n := range read {
			s.types[k][cid] += n
		}
	}
}

// plan maps every fact to the schema and notes the classes property signatures imply for untyped names.
func (pp *population) plan(ctx context.Context, dx *DocExtraction, s *docState) ([]planned, map[string]string) {
	var out []planned
	inferred := map[string]string{}
	infer := func(k, need string) {
		if _, ok := inferred[k]; !ok {
			inferred[k] = need
		}
	}
	for _, read := range dx.Facts {
		f := pp.polarised(read)
		sk := textutil.EntityKey(f.Subject)
		sCls := s.docType(sk)
		isRel, ok := f.HasObject, ""
		if isRel {
			ok = textutil.EntityKey(f.Object)
		}
		vk := textutil.EntityKey(f.Value)
		if !isRel && f.Datatype == "" && (len(s.types[vk]) > 0 || len(pp.entIx[vk]) > 0) {
			isRel, ok = true, vk
			s.setSurface(ok, f.Value)
		}
		if isRel {
			if pl := pp.planRelation(ctx, dx, s, f, sk, ok, sCls, infer); pl != nil {
				out = append(out, *pl)
			}
			continue
		}
		dtype, _ := knowledge.Normalize(valueOf(f), f.Datatype)
		pid, how, found := pp.mapDataProp(ctx, f, sCls, dtype)
		if m := pp.repairAttribute(ctx, f, pid, sCls, dtype); m != nil {
			f, pid, how, found = m.f, m.ref.id, m.how, true
		}
		if !found {
			pp.inc("unmapped_facts", 1)
			pp.unmap(dx.DocID, "property", f.Predicate, f.Quote)
			continue
		}
		if sCls == "" {
			infer(sk, pp.o.Properties[pid].Domain)
		}
		out = append(out, planned{f: f, sk: sk, pid: pid, how: how, literal: f.Value, hasLit: f.HasValue})
	}
	return out, inferred
}

// valueOf is a fact's value, nil when it has none.
func valueOf(f *RawFact) any {
	if !f.HasValue {
		return nil
	}
	return f.Value
}

// planRelation maps a relation to an object property (or, for an untyped object, to a data property that reads
// it as a literal), nil when it maps to nothing.
func (pp *population) planRelation(ctx context.Context, dx *DocExtraction, s *docState, f *RawFact,
	sk, ok, sCls string, infer func(k, need string)) *planned {
	oCls := ""
	if ok != "" {
		oCls = s.docType(ok)
	}
	ref, how, found := pp.mapObjectProp(ctx, f, sCls, oCls)
	if !found && oCls == "" {
		if pid, dh, dok := pp.mapDataProp(ctx, f, sCls, "string"); dok {
			return &planned{f: f, sk: sk, pid: pid, how: dh, literal: f.Object, hasLit: f.HasObject}
		}
	}
	if m := pp.repairRelation(ctx, f, ref, found, sCls, oCls); m != nil {
		f, ref, how, found = m.f, m.ref, m.how, true
		sk, ok = textutil.EntityKey(f.Subject), textutil.EntityKey(f.Object)
	}
	if !found {
		pp.inc("unmapped_facts", 1)
		pp.unmap(dx.DocID, "property", f.Predicate, f.Quote)
		return nil
	}
	p := pp.o.Properties[ref.id]
	first, second := p.Domain, p.Range
	if ref.inv {
		first, second = p.Range, p.Domain
	}
	for _, kn := range [][2]string{{sk, first}, {ok, second}} {
		if s.docType(kn[0]) == "" {
			infer(kn[0], kn[1])
		}
	}
	return &planned{f: f, sk: sk, ok: ok, pid: ref.id, inv: ref.inv, how: how}
}

// resolveAll resolves every typed or used name of the document to an entity.
func (pp *population) resolveAll(ctx context.Context, s *docState, plans []planned, inferred map[string]string) (
	map[string]string, error) {
	used := strset{}
	for _, pl := range plans {
		for _, k := range []string{pl.sk, pl.ok} {
			if k != "" {
				used[k] = true
			}
		}
	}
	keys := strset{}
	keys.union(used)
	for k := range s.types {
		keys[k] = true
	}
	entOf := map[string]string{}
	for _, k := range keys.sorted() {
		cls := s.docType(k)
		need, inf := inferred[k]
		wasInferred := cls == "" && inf
		if wasInferred {
			cls = need
		}
		if cls == "" && !used[k] {
			continue
		}
		surf, ok := s.surface[k]
		if !ok {
			surf = k
		}
		id, created, err := pp.resolve(ctx, surf, cls, s.said[k])
		if err != nil {
			return nil, err
		}
		entOf[k] = id
		if created && wasInferred {
			pp.inc("types_inferred", 1)
		}
	}
	return entOf, nil
}

// mentions records where the document names each resolved entity. A document that is read again keeps the mentions that
// are the same and loses the ones that are not found any more, unless a part of it could not be read.
func (pp *population) mentions(dx *DocExtraction, entOf map[string]string) {
	var rows []store.Row
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		if eid := entOf[textutil.EntityKey(m.Text)]; eid != "" {
			cls := ""
			if e := pp.ents[eid]; e != nil {
				cls = e.class
			}
			rows = append(rows, store.Row{"doc_id": dx.DocID, "start": m.Start, "end": m.End, "text": m.Text,
				"entity_id": eid, "class_id": cls})
		}
	}
	pp.later(func(ctx context.Context) error { return pp.rewrite(ctx, dx, rows) })
}

// rewrite brings the stored mentions of a document in line with the ones just read.
func (pp *population) rewrite(ctx context.Context, dx *DocExtraction, rows []store.Row) error {
	st := pp.k.Store()
	return st.InTx(ctx, func(ctx context.Context) error {
		had, err := st.Rows(ctx, knowledge.Mentions, store.Query{Where: expr.Eq("doc_id", dx.DocID)})
		if err != nil {
			return err
		}
		fresh, stale := changedMentions(had, rows)
		if len(stale) > 0 && dx.Failed == 0 {
			if _, err := st.Delete(ctx, knowledge.Mentions, expr.In("id", stale...)); err != nil {
				return err
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		return st.InsertMany(ctx, knowledge.Mentions, fresh)
	})
}

// changedMentions compares the mentions a document had with the ones just read: the rows that are new, and the ids of
// those that are there no more.
func changedMentions(had, read []store.Row) ([]store.Row, []string) {
	key := func(r store.Row) string {
		return fmt.Sprint(store.Int(r, "start"), store.Int(r, "end"), store.Str(r, "entity_id"),
			store.Str(r, "class_id"), store.Str(r, "text"))
	}
	left := map[string][]string{}
	for _, r := range had {
		left[key(r)] = append(left[key(r)], store.Str(r, "id"))
	}
	var fresh []store.Row
	for _, r := range read {
		if ids := left[key(r)]; len(ids) > 0 {
			left[key(r)] = ids[1:]
			continue
		}
		fresh = append(fresh, r)
	}
	var stale []string
	for _, k := range basic.SortedKeys(left) {
		stale = append(stale, left[k]...)
	}
	return fresh, stale
}
