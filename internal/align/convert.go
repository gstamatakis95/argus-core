// Conversions from the domain's values to AlignService messages.

package align

import (
	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
)

// i32 narrows a count for a message.
func i32(n int) int32 {
	return int32(n)
}

// vocabMsg converts vocabulary metadata.
func vocabMsg(m VocabMeta) *alignv1.Vocabulary {
	return &alignv1.Vocabulary{Id: m.ID, Name: m.Name, Version: m.Version, License: m.License,
		Homepage: m.Homepage, About: m.About, Classes: i32(m.Classes), Properties: i32(m.Properties)}
}

// termMsg converts a term.
func termMsg(t TermBrief) *alignv1.Term {
	return &alignv1.Term{Id: t.ID, Iri: t.IRI, Vocab: t.Vocab, Kind: t.Kind, Label: t.Label, Comment: t.Comment}
}

// slotTermMsg converts a row of a slot, nil stays nil.
func slotTermMsg(t *SlotTerm) *alignv1.SlotTerm {
	if t == nil {
		return nil
	}
	sig := map[string]float64{}
	for k, v := range t.Signals {
		if f, ok := v.(float64); ok {
			sig[k] = f
		}
	}
	return &alignv1.SlotTerm{Row: t.Row, Term: t.Term, Iri: t.IRI, Label: t.Label, Comment: t.Comment,
		Vocab: t.Vocab, Relation: t.Relation, Confidence: t.Confidence, Status: t.Status, Origin: t.Origin,
		Why: t.Why, Signals: sig, DecidedBy: t.DecidedBy, DecidedAt: t.DecidedAt, Note: t.Note}
}

// slotTermsMsg converts rows of a slot.
func slotTermsMsg(ts []SlotTerm) []*alignv1.SlotTerm {
	out := make([]*alignv1.SlotTerm, len(ts))
	for i := range ts {
		out[i] = slotTermMsg(&ts[i])
	}
	return out
}

// slotMsg converts a slot.
func slotMsg(s *Slot) *alignv1.Slot {
	out := &alignv1.Slot{State: s.State, Accepted: slotTermMsg(s.Accepted), Suggestion: slotTermMsg(s.Suggestion),
		Alternatives: slotTermsMsg(s.Alternatives), Rejected: slotTermsMsg(s.Rejected)}
	if s.NoMatch != nil {
		out.NoMatch = &alignv1.NoMatch{By: s.NoMatch.By, At: s.NoMatch.At, Note: s.NoMatch.Note}
	}
	return out
}

// refMsg converts a reference, nil stays nil.
func refMsg(r *ref) *alignv1.Ref {
	if r == nil {
		return nil
	}
	return &alignv1.Ref{Id: r.ID, Label: r.Label}
}

// baseMsg converts what classes and properties share.
func baseMsg(e ElementView) *alignv1.Element {
	out := &alignv1.Element{Id: e.ID, Kind: e.Kind, Label: e.Label, Definition: e.Definition, Aliases: e.Aliases,
		Locked: e.Locked, Review: e.Review, Unmatched: e.Unmatched, Slots: map[string]*alignv1.Slot{}}
	for _, k := range e.Slots.Order {
		out.Slots[k] = slotMsg(e.Slots.ByID[k])
	}
	return out
}

// elementMsg converts a class or property view.
func elementMsg(el any) *alignv1.Element {
	switch e := el.(type) {
	case classView:
		out := baseMsg(e.ElementView)
		out.Parent, out.Depth = refMsg(e.Parent), i32(e.Depth)
		return out
	case propertyView:
		out := baseMsg(e.ElementView)
		out.Domain, out.Range, out.Pkind = refMsg(e.Domain), refMsg(e.Range), e.PKind
		return out
	}
	return nil
}

// stateMsg converts the state of the last matching run, nil stays nil.
func stateMsg(s *State) *alignv1.State {
	if s == nil {
		return nil
	}
	return &alignv1.State{At: s.At, OntologyVersion: s.OntologyVersion, Embedder: s.Embedder,
		Suggestions: i32(s.Suggestions), Vocabularies: s.Vocabularies}
}

// viewMsg converts the Standards screen.
func viewMsg(v *View) *alignv1.ViewResponse {
	out := &alignv1.ViewResponse{State: stateMsg(v.State), Stale: i32(v.Stale), SuggestAt: v.SuggestAt,
		Counts: map[string]*alignv1.Counts{}}
	for _, m := range v.Vocabularies {
		out.Vocabularies = append(out.Vocabularies, vocabMsg(m))
	}
	for _, e := range v.Elements {
		out.Elements = append(out.Elements, elementMsg(e))
	}
	for vid, c := range v.Counts {
		cs := &alignv1.Counts{States: map[string]int32{}}
		for k, n := range c {
			cs.States[k] = i32(n)
		}
		out.Counts[vid] = cs
	}
	for _, r := range v.Relations {
		out.Relations = append(out.Relations, &alignv1.Relation{Id: r.ID, Help: r.Help})
	}
	return out
}

// refsMsg converts term references.
func refsMsg(rs []TermRef) []*alignv1.TermRef {
	out := make([]*alignv1.TermRef, len(rs))
	for i, r := range rs {
		out[i] = &alignv1.TermRef{Id: r.ID, Label: r.Label}
	}
	return out
}

// optI32 converts an optional count.
func optI32(n *int) *int32 {
	if n == nil {
		return nil
	}
	v := i32(*n)
	return &v
}

// termDetailMsg converts a term lookup.
func termDetailMsg(d *TermDetail) *alignv1.GetTermResponse {
	out := &alignv1.GetTermResponse{Term: termMsg(d.TermBrief), Path: refsMsg(d.Path), Parents: refsMsg(d.Parents),
		VocabName: d.VocabName, MoreProperties: optI32(d.MoreProperties),
		InheritedProperties: optI32(d.InheritedProperties), Children: optI32(d.Children)}
	if d.Properties != nil {
		out.Properties = refsMsg(*d.Properties)
	}
	if d.Domains != nil {
		out.Domains, out.Ranges = refsMsg(*d.Domains), refsMsg(*d.Ranges)
	}
	return out
}
