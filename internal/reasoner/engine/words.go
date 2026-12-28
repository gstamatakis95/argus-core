// Statements in words.

package engine

import (
	"slices"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// StatementWords says a statement.
func StatementWords(st *reasonerv1.Statement) []Word {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_Declare:
		return slices.Concat(word(kindWord(a.Declare.GetKind()), a.Declare.GetName()), plain(" is a term"))
	case *reasonerv1.Statement_SubClassOf:
		return everyIs(a.SubClassOf.GetSub(), a.SubClassOf.GetSup())
	case *reasonerv1.Statement_PartOf:
		return everyIs(Named(a.PartOf.GetPart()), SomeExpr(RelationOf(a.PartOf), Named(a.PartOf.GetWhole())))
	case *reasonerv1.Statement_EquivalentClasses:
		return classesWords(a.EquivalentClasses, " mean the same")
	case *reasonerv1.Statement_DisjointClasses:
		return classesWords(a.DisjointClasses, " have nothing in common")
	case *reasonerv1.Statement_ClassAssertion:
		who := word(Individual, a.ClassAssertion.GetIndividual())
		return append(who, exprWords(a.ClassAssertion.GetClass(), false)...)
	case *reasonerv1.Statement_PropertyAssertion:
		return linkWords(a.PropertyAssertion)
	case *reasonerv1.Statement_NegativePropertyAssertion:
		return append(plain("it is not so that "), linkWords(a.NegativePropertyAssertion)...)
	case *reasonerv1.Statement_SameAs:
		return namesWords(Individual, a.SameAs, " are the same")
	case *reasonerv1.Statement_DifferentFrom:
		return namesWords(Individual, a.DifferentFrom, " are different")
	}
	return relationWords(st)
}

// relationWords says a statement about properties.
func relationWords(st *reasonerv1.Statement) []Word {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		var out []Word
		for i, r := range a.SubPropertyOf.GetChain() {
			if i > 0 {
				out = append(out, Word{Text: ", then "})
			}
			out = append(out, quoted(r)...)
		}
		return slices.Concat(out, plain(" means "), quoted(a.SubPropertyOf.GetSup()))
	case *reasonerv1.Statement_InverseOf:
		return slices.Concat(quoted(a.InverseOf.GetProperty()), plain(" is the opposite of "),
			quoted(a.InverseOf.GetInverse()))
	case *reasonerv1.Statement_Characteristic:
		return append(quoted(a.Characteristic.GetProperty()), characteristicWord(a.Characteristic.GetCharacteristic()))
	case *reasonerv1.Statement_Domain:
		return slices.Concat(plain("whatever "), link(a.Domain.GetProperty()), plain("something"),
			exprWords(a.Domain.GetDomain(), false))
	case *reasonerv1.Statement_Range:
		return slices.Concat(plain("whatever something "), link(a.Range.GetProperty()),
			exprWords(a.Range.GetRange(), false))
	case *reasonerv1.Statement_HasKey:
		out := append(plain("no two "), word(Class, a.HasKey.GetClass())...)
		out = append(out, Word{Text: " share"})
		for _, r := range a.HasKey.GetProperties() {
			out = append(append(out, Word{Text: " "}), quoted(r)...)
		}
		return out
	case *reasonerv1.Statement_DisjointProperties:
		return namesWords(Property, a.DisjointProperties, " never link the same two things")
	}
	return nil
}

// characteristicWord says a characteristic after the property.
func characteristicWord(c reasonerv1.Characteristic) Word {
	return Word{Text: map[reasonerv1.Characteristic]string{
		reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE:         " can be followed step by step",
		reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC:          " goes both ways",
		reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC:         " never goes both ways",
		reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE:        " never links a thing to itself",
		reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL:         " leads to one thing at most",
		reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL: " starts from one thing at most",
	}[c]}
}

// kindWord is the word kind of a term.
func kindWord(k reasonerv1.TermKind) WordKind {
	switch k {
	case reasonerv1.TermKind_TERM_KIND_CLASS:
		return Class
	case reasonerv1.TermKind_TERM_KIND_INDIVIDUAL:
		return Individual
	}
	return Property
}

// word is a sentence of one name.
func word(k WordKind, name string) []Word {
	return []Word{{Kind: k, Text: name}}
}

// quoted is a property named rather than used as a verb.
func quoted(r string) []Word {
	return []Word{{Text: `"`}, {Kind: Property, Text: r}, {Text: `"`}}
}

// everyIs says sub ⊑ sup.
func everyIs(sub, sup *reasonerv1.ClassExpr) []Word {
	return slices.Concat(plain("every "), exprWords(sub, true), exprWords(sup, false))
}

// linkWords says a link between two individuals or to a value.
func linkWords(p *reasonerv1.PropertyAssertion) []Word {
	out := append(word(Individual, p.GetSubject()), link(p.GetProperty())...)
	if l := p.GetLiteral(); l != nil {
		return append(out, Word{Text: `"` + l.GetLexical() + `"`})
	}
	return append(out, Word{Kind: Individual, Text: p.GetIndividual()})
}

// classesWords says something about a list of classes.
func classesWords(l *reasonerv1.ClassList, what string) []Word {
	var out []Word
	for i, e := range l.GetItems() {
		if i > 0 {
			out = append(out, Word{Text: " and "})
		}
		out = append(out, exprWords(e, true)...)
	}
	return append(out, Word{Text: what})
}

// namesWords says something about a list of names.
func namesWords(k WordKind, l *reasonerv1.Names, what string) []Word {
	var out []Word
	for i, s := range l.GetNames() {
		if i > 0 {
			out = append(out, Word{Text: " and "})
		}
		out = append(out, Word{Kind: k, Text: s})
	}
	return append(out, Word{Text: what})
}

// FactWords says a fact.
func FactWords(f Fact) []Word {
	switch f.Relation {
	case IsA:
		return everyIs(Named(f.Subject), Named(f.Object))
	case InstanceOf:
		return append(word(Individual, f.Subject), exprWords(Named(f.Object), false)...)
	case SameAs:
		return namesWords(Individual, &reasonerv1.Names{Names: []string{f.Subject, f.Object}}, " are the same")
	}
	if f.Every {
		return everyIs(Named(f.Subject), SomeExpr(f.Relation, Named(f.Object)))
	}
	return slices.Concat(word(Individual, f.Subject), link(f.Relation), word(Individual, f.Object))
}
