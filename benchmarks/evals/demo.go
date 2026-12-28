// The planted knowledge scenario as data, for the demo that serves it (argus demo --domain knowledge).

package evals

import "github.com/gstamatakis95/argus-knowledge-base/internal/registry"

// KnowledgeFact is one planted fact: subject, property, object or value, assertion status, date, quote, the fate
// contradiction handling should give it, and whether a person locked it.
type KnowledgeFact = scenarioFact

// KnowledgeOntology is the scenario's ontology as registry ops (evals/knowledge.ONTOLOGY).
func KnowledgeOntology() []registry.Op {
	ops := []registry.Op{}
	for _, c := range [][3]string{{"c_org", "organization", ""}, {"c_acc", "account", "c_org"},
		{"c_person", "person", ""}, {"c_contact", "contact", "c_person"}, {"c_feature", "feature", ""},
		{"c_tool", "tool", ""}, {"c_plan", "plan", ""}, {"c_ticket", "ticket", ""}} {
		op := registry.Op{"op": "add_class", "id": c[0], "label": c[1]}
		if c[2] != "" {
			op["parent"] = c[2]
		}
		ops = append(ops, op)
	}
	for _, p := range [][6]string{{"p_uses", "object", "uses", "c_acc", "c_feature", "many"},
		{"p_int", "object", "integrates with", "c_acc", "c_tool", "many"},
		{"p_sub", "object", "subscribes to", "c_acc", "c_plan", "one"},
		{"p_works", "object", "works for", "c_contact", "c_acc", "one"},
		{"p_raised", "object", "raised by", "c_ticket", "c_acc", "one"},
		{"p_email", "data", "email", "c_person", "string", "one"}} {
		ops = append(ops, registry.Op{"op": "add_property", "id": p[0], "kind": p[1], "label": p[2], "domain": p[3],
			"range": p[4], "cardinality": p[5]})
	}
	return append(ops, registry.Op{"op": "set_key", "target": "c_person", "property": "p_email"})
}

// KnowledgeEntities are the scenario's entities: name, class and the real-world group.
func KnowledgeEntities() [][3]string {
	return scenarioEntities
}

// KnowledgeFacts are the scenario's planted facts.
func KnowledgeFacts() []KnowledgeFact {
	return scenarioFacts
}
