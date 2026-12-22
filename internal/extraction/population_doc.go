// Population of one document: types per name, facts mapped to the schema, entities resolved (typed mentions
// first, then names typed only through a property signature), mentions recorded, then each fact asserted.

package extraction

import (
	"context"

	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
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
	pp      *Population
	types   map[string]map[string]int
	surface map[string]string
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

// count adds one sighting of a class for a name.
func (s *docState) count(k, cid string) {
	if s.types[k] == nil {
		s.types[k] = map[string]int{}
	}
	s.types[k][cid]++
}

// setSurface remembers the first wording of a name.
func (s *docState) setSurface(k, text string) {
	if _, ok := s.surface[k]; !ok {
		s.surface[k] = text
	}
}

// unmap records something the ontology has no class or property for.
func (pp *Population) unmap(docID, kind, label, context string) {
	pp.unmapped = append(pp.unmapped, store.Row{"doc_id": docID, "kind": kind, "label": label, "context": context})
}

// document populates the knowledge base from one document's extraction.
func (pp *Population) document(ctx context.Context, dx *DocExtraction) error {
	s := &docState{pp: pp, types: map[string]map[string]int{}, surface: map[string]string{}}
	pp.typesOf(dx, s)
	plans, inferred := pp.plan(dx, s)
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
	if err := pp.mentions(ctx, dx, entOf); err != nil {
		return err
	}
	for _, pl := range plans {
		sid, oid := entOf[pl.sk], ""
		if pl.ok != "" {
			oid = entOf[pl.ok]
		}
		if pl.inv {
			sid, oid = oid, sid
		}
		if sid == "" || (pl.ok != "" && oid == "") {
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

// typesOf counts the classes each name is given in the document.
func (pp *Population) typesOf(dx *DocExtraction, s *docState) {
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		s.setSurface(NameKey(m.Text), m.Text)
		if cid := pp.mapClass(m.TypeLabel); cid != "" {
			s.count(NameKey(m.Text), cid)
		} else if m.TypeLabel != "" {
			pp.unmap(dx.DocID, "class", m.TypeLabel, m.Text)
		}
	}
	for _, f := range dx.Facts {
		for _, nt := range [][2]string{{f.Subject, f.SubjectType}, {f.Object, f.ObjectType}} {
			if nt[0] == "" {
				continue
			}
			s.setSurface(NameKey(nt[0]), nt[0])
			if cid := pp.mapClass(nt[1]); cid != "" && len(s.types[NameKey(nt[0])]) == 0 {
				s.count(NameKey(nt[0]), cid)
			}
		}
	}
}

// plan maps every fact to the schema and notes the classes property signatures imply for untyped names.
func (pp *Population) plan(dx *DocExtraction, s *docState) ([]planned, map[string]string) {
	var out []planned
	inferred := map[string]string{}
	infer := func(k, need string) {
		if _, ok := inferred[k]; !ok {
			inferred[k] = need
		}
	}
	for _, read := range dx.Facts {
		f := pp.polarised(read)
		sk := NameKey(f.Subject)
		sCls := s.docType(sk)
		isRel, ok := f.HasObject, ""
		if isRel {
			ok = NameKey(f.Object)
		}
		vk := NameKey(f.Value)
		if !isRel && f.Datatype == "" && (len(s.types[vk]) > 0 || len(pp.entIx[vk]) > 0) {
			isRel, ok = true, vk
			s.setSurface(ok, f.Value)
		}
		if isRel {
			if pl := pp.planRelation(dx, s, f, sk, ok, sCls, infer); pl != nil {
				out = append(out, *pl)
			}
			continue
		}
		dtype, _ := knowledge.Normalize(valueOf(f), f.Datatype)
		pid, how, found := pp.mapDataProp(f.Predicate, sCls, dtype)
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
// it as a literal); nil when it maps to nothing.
func (pp *Population) planRelation(dx *DocExtraction, s *docState, f *RawFact, sk, ok, sCls string,
	infer func(k, need string)) *planned {
	oCls := ""
	if ok != "" {
		oCls = s.docType(ok)
	}
	ref, how, found := pp.mapObjectProp(f.Predicate, sCls, oCls)
	if !found && oCls == "" {
		if pid, dh, dok := pp.mapDataProp(f.Predicate, sCls, "string"); dok {
			return &planned{f: f, sk: sk, pid: pid, how: dh, literal: f.Object, hasLit: f.HasObject}
		}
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
func (pp *Population) resolveAll(ctx context.Context, s *docState, plans []planned, inferred map[string]string) (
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
		id, created, err := pp.resolve(ctx, surf, cls)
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

// mentions records where the document names each resolved entity.
func (pp *Population) mentions(ctx context.Context, dx *DocExtraction, entOf map[string]string) error {
	var rows []store.Row
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		if eid := entOf[NameKey(m.Text)]; eid != "" {
			cls := ""
			if e := pp.ents[eid]; e != nil {
				cls = e.class
			}
			rows = append(rows, store.Row{"doc_id": dx.DocID, "start": m.Start, "end": m.End, "text": m.Text,
				"entity_id": eid, "class_id": cls})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return pp.k.Store().InsertMany(ctx, knowledge.Mentions, rows)
}
