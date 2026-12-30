// Observations: which type words name which instances, which predicates connect which pairs (or carry which
// values), and the hints the sources state. With a consolidating backend the vocabulary is first consolidated in
// two global passes, and a predicate's observation key carries its type signature.

package extraction

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// sigType is the type of one side of a predicate's signature: "?" for none or a dropped word, "value" for a
// literal type word, else its canonical word.
func (d *Discovery) sigType(label string) string {
	k := textutil.NormLabel(label)
	if k == "" || d.droppedTypes[k] {
		return "?"
	}
	if d.literalTypes[k] {
		return "value"
	}
	if c, ok := d.typeCanon[k]; ok {
		return c
	}
	return k
}

// pkey is the observation key of a fact's predicate, empty for a type statement.
func (d *Discovery) pkey(f *RawFact) string {
	key := knowledge.PredKey(f.Predicate)
	if key == "" || typeStatement(key) {
		return ""
	}
	if strings.HasPrefix(f.Quote, "|") && f.SubjectType != "" {
		key += "@" + textutil.NormLabel(f.SubjectType)
	}
	if d.sigKeys {
		ot := f.Datatype
		if f.HasObject {
			ot = d.sigType(f.ObjectType)
		} else if ot == "" {
			ot = "value"
		}
		key += "#" + d.sigType(f.SubjectType) + ">" + ot
	}
	return key
}

// observe collects what the readings say about types, entities, predicates and hints.
func (d *Discovery) observe(dxs []*DocExtraction) {
	d.types, d.surface, d.entType = map[string]*typeObs{}, map[string]*counter[string]{}, map[string]*counter[string]{}
	d.entSaid = map[string]*counter[string]{}
	d.rels, d.atts, d.hints = map[string]*predObs{}, map[string]*predObs{}, nil
	subjects := strset{}
	for _, dx := range dxs {
		d.observeTypes(dx, subjects)
	}
	typed := strset{}
	for k := range d.entType {
		typed[k] = true
	}
	for _, dx := range dxs {
		for _, f := range dx.Facts {
			d.observeFact(dx, f, typed, subjects)
		}
	}
	for _, o := range d.rels {
		o.ev = topEvidence(o.ev)
	}
	for _, o := range d.atts {
		o.ev = topEvidence(o.ev)
	}
	for _, t := range d.types {
		t.ev = topEvidence(t.ev)
	}
}

// observeTypes records the typed mentions, the subjects and the hints of one document.
func (d *Discovery) observeTypes(dx *DocExtraction, subjects strset) {
	for _, m := range dx.Mentions {
		if m.Pronoun {
			continue
		}
		ek := textutil.EntityKey(m.Text)
		d.surf(ek).add(m.Text, 1)
		if m.TypeLabel != "" {
			d.typeEv(m.TypeLabel, ek, dx, m.Start, m.End, m.Text)
			if !m.Speaker {
				d.saidOf(ek, m.TypeLabel)
			}
		}
	}
	for _, f := range dx.Facts {
		d.observeSubject(f, subjects)
		sides := [][2]string{{f.Subject, f.SubjectType}}
		if f.HasObject {
			sides = append(sides, [2]string{f.Object, f.ObjectType})
		}
		for _, s := range sides {
			d.saidOf(textutil.EntityKey(s[0]), s[1])
			if _, seen := d.entType[textutil.EntityKey(s[0])]; s[0] != "" && s[1] != "" && !seen {
				d.typeEv(s[1], textutil.EntityKey(s[0]), dx, f.Start, f.End, f.Quote)
			}
		}
	}
	for _, h := range dx.Hints {
		ev := evRow{"doc_id": dx.DocID, "start": h.Start, "end": h.End, "quote": h.Quote}
		if h.Kind == "definition" {
			t := d.typesGet(textutil.NormLabel(h.A))
			t.labels.add(strings.ToLower(h.A), 3)
			if t.definition == "" {
				t.definition = h.B
			}
			t.docs[dx.DocID] = true
			t.ev = append(t.ev, ev)
			continue
		}
		ev["b_label"] = strings.ToLower(h.B)
		d.hints = append(d.hints, hint{h.Kind, textutil.NormLabel(h.A), textutil.NormLabel(h.B), ev})
	}
}

// observeSubject records what a fact is about, and when it was read from a table, that a row is about it.
func (d *Discovery) observeSubject(f *RawFact, subjects strset) {
	k := textutil.EntityKey(f.Subject)
	subjects[k] = true
	d.surf(k).add(f.Subject, 0)
	if tk := textutil.NormLabel(f.SubjectType); tk != "" && !d.literalTypes[tk] && strings.HasPrefix(f.Quote, "|") {
		d.typesGet(tk).rows[k] = true
	}
}

// objectOf is the key of the thing a fact relates its subject to, and whether there is one. An object that nothing else
// says anything about is a value, and a value that has a type elsewhere is a thing.
func objectOf(f *RawFact, typed, subjects strset) (string, bool) {
	if f.HasObject {
		k := textutil.EntityKey(f.Object)
		return k, typed[k] || subjects[k]
	}
	if k := textutil.EntityKey(f.Value); f.Datatype == "" && typed[k] {
		return k, true
	}
	return "", false
}

// observeFact records one fact under its predicate key, as a relation or an attribute.
func (d *Discovery) observeFact(dx *DocExtraction, f *RawFact, typed, subjects strset) {
	sk := textutil.EntityKey(f.Subject)
	ok, isRel := objectOf(f, typed, subjects)
	key := d.pkey(f)
	if key == "" {
		return
	}
	if isRel {
		key = d.splitKey(key, pair{sk, ok})
	}
	asserted := f.Status == "asserted"
	var o *predObs
	if isRel {
		o = getObs(d.rels, key)
		p := pair{sk, ok}
		o.anyPairs[p] = true
		if asserted {
			o.addPair(p, dx.DocID)
			addSD(o.bySD, pair{sk, dx.DocID}, ok)
		}
	} else {
		o = getObs(d.atts, key)
		raw := f.Value
		if f.HasObject {
			raw = f.Object
		}
		dtype, norm := knowledge.Normalize(raw, f.Datatype)
		o.dtypes.add(dtype, 1)
		p := pair{sk, norm}
		o.anyPairs[p] = true
		if asserted {
			o.addPair(p, dx.DocID)
			addSD(o.bySD, pair{sk, dx.DocID}, norm)
		}
	}
	lw := strings.ToLower(f.Predicate)
	if asserted {
		o.labels.add(lw, 1)
	} else {
		o.labels.add(lw, 0)
	}
	o.docs[dx.DocID] = true
	if asserted {
		ev := evidenceOf(dx, f)
		o.ev = append(o.ev, evRow{"doc_id": ev.DocID, "revision": ev.Revision, "start": ev.Start, "end": ev.End,
			"quote": ev.Quote, "speaker": loose.NilIfBlank(ev.Speaker), "context": ev.Context})
	}
}

// getObs returns the observation of a key, adding it when new.
func getObs(m map[string]*predObs, k string) *predObs {
	o, ok := m[k]
	if !ok {
		o = newPredObs()
		m[k] = o
	}
	return o
}

// addSD adds a value to a subject-document set.
func addSD(m map[pair]strset, k pair, v string) {
	if m[k] == nil {
		m[k] = strset{}
	}
	m[k][v] = true
}

// topEvidence keeps the three shortest quotes, so the evidence is the same in any document order.
func topEvidence(ev []evRow) []evRow {
	sort.SliceStable(ev, func(i, j int) bool {
		qi, qj := ev[i]["quote"].(string), ev[j]["quote"].(string)
		if utf8.RuneCountInString(qi) != utf8.RuneCountInString(qj) {
			return utf8.RuneCountInString(qi) < utf8.RuneCountInString(qj)
		}
		if qi != qj {
			return qi < qj
		}
		return ev[i]["start"].(int) < ev[j]["start"].(int)
	})
	if len(ev) > 3 {
		return ev[:3]
	}
	return ev
}

// saidOf counts a type word that the text itself gives an entity.
func (d *Discovery) saidOf(ek, label string) {
	if ek == "" || label == "" {
		return
	}
	if d.entSaid[ek] == nil {
		d.entSaid[ek] = newCounter[string]()
	}
	d.entSaid[ek].add(textutil.NormLabel(label), 1)
}

// typeEv records that an entity carries a type word.
func (d *Discovery) typeEv(label, ek string, dx *DocExtraction, start, end int, quote string) {
	tk := textutil.NormLabel(label)
	if tk == "" || d.literalTypes[tk] {
		return
	}
	t := d.typesGet(tk)
	t.labels.add(strings.ToLower(label), 1)
	t.inst[ek] = true
	t.docs[dx.DocID] = true
	c, ok := d.entType[ek]
	if !ok {
		c = newCounter[string]()
		d.entType[ek] = c
	}
	c.add(tk, 1)
	t.ev = append(t.ev, evRow{"doc_id": dx.DocID, "start": start, "end": end, "quote": quote})
}

// canonicalize asks a consolidating backend, in two global passes, which type words and which predicate wordings
// mean the same thing. The answers add merge edges, parent hints and literal-valued type words, evidence
// thresholds still apply.
func (d *Discovery) canonicalize(ctx context.Context, dxs []*DocExtraction, samples []int) {
	d.typeCanon, d.typeParent = map[string]string{}, map[string]string{}
	d.literalTypes, d.droppedTypes = strset{}, strset{}
	d.predCanon, d.predSingle = map[string]predCanon{}, map[string]bool{}
	cons, ok := d.backend.(Consolidator)
	d.sigKeys = ok
	if !ok {
		return
	}
	idx := samples
	if idx == nil {
		for i := range max(1, cons.ConsensusSamples()) {
			idx = append(idx, i)
		}
	}
	need := len(idx)/2 + 1
	d.canonTypes(ctx, cons, dxs, idx, need)
	d.canonPreds(ctx, cons, dxs, idx, need)
}
