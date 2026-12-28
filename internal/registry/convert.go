// Conversions between the registry's protobuf messages and the op and element shapes the log stores.

package registry

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"

	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
)

// timeString writes a timestamp as the store writes times: a day at midnight UTC as the date, else an instant.
func timeString(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return ""
	}
	t := ts.AsTime().UTC()
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 {
		return t.Format("2006-01-02")
	}
	return bitemporal.Micros(t)
}

// timestamp reads a stored time (a date or an instant), nil when empty or unreadable.
func timestamp(s string) *timestamppb.Timestamp {
	if s == "" {
		return nil
	}
	n, err := bitemporal.NormTime(s)
	if err != nil || n == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02T15:04:05.999999-07:00"} {
		if t, err := time.Parse(layout, n); err == nil {
			return timestamppb.New(t)
		}
	}
	return nil
}

// Point reads a time point of a request.
func Point(tp *commonv1.TimePoint) bitemporal.Point {
	if tp == nil {
		return bitemporal.Point{}
	}
	return bitemporal.Point{ValidAt: timeString(tp.GetValidAt()), TxAt: timeString(tp.GetKnownAt())}
}

// versionOf reads a version message, empty for none.
func versionOf(v *registryv1.Version) string {
	if v == nil {
		return ""
	}
	return versionString([3]int{int(v.GetMajor()), int(v.GetMinor()), int(v.GetPatch())})
}

// versionMsg writes a version string as a message.
func versionMsg(s string) *registryv1.Version {
	v, err := parseVersion(s)
	if err != nil {
		return nil
	}
	return &registryv1.Version{Major: int32(v[0]), Minor: int32(v[1]), Patch: int32(v[2])}
}

// setStr sets a field of an op when the value is not empty.
func setStr(op Op, k, v string) {
	if v != "" {
		op[k] = v
	}
}

// setList sets a list field of an op when it is not empty.
func setList(op Op, k string, v []string) {
	if len(v) > 0 {
		op[k] = toAny(v)
	}
}

// toAny turns a string list into a JSON list.
func toAny(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// setValidity sets valid_from and valid_to of an op from a Validity.
func setValidity(op Op, v *commonv1.Validity) {
	setStr(op, "valid_from", timeString(v.GetFrom()))
	setStr(op, "valid_to", timeString(v.GetTo()))
}

// kindName is the op name of a property kind.
func kindName(k registryv1.PropertyKind) string {
	if k == registryv1.PropertyKind_PROPERTY_KIND_DATA {
		return "data"
	}
	return "object"
}

// cardName is the op name of a cardinality, empty when unset.
func cardName(c registryv1.Cardinality) string {
	switch c {
	case registryv1.Cardinality_CARDINALITY_ONE:
		return "one"
	case registryv1.Cardinality_CARDINALITY_MANY:
		return "many"
	}
	return ""
}

// opFromProto turns an op message into the op the log stores.
func opFromProto(m *registryv1.Op) (Op, error) {
	op, err := structuralOp(m)
	if err != nil {
		return nil, err
	}
	if op == nil {
		op = detailOp(m)
	}
	if op == nil {
		return nil, &OpError{Code: "unknown_op", Msg: "empty op"}
	}
	setStr(op, "effective", m.GetEffective())
	return op, nil
}

// structuralOp converts the ops that add, move, merge, split or retire elements, nil for the others.
func structuralOp(m *registryv1.Op) (Op, error) {
	switch x := m.GetOp().(type) {
	case *registryv1.Op_AddClass:
		a := x.AddClass
		op := Op{"op": "add_class", "id": a.GetId(), "label": a.GetLabel()}
		setStr(op, "definition", a.GetDefinition())
		setList(op, "aliases", a.GetAliases())
		setStr(op, "parent", a.GetParent())
		setList(op, "examples", a.GetExamples())
		setValidity(op, a.GetValidity())
		if a.GetId() == "" {
			delete(op, "id")
		}
		return op, nil
	case *registryv1.Op_AddProperty:
		return addPropertyOp(x.AddProperty), nil
	case *registryv1.Op_SetParent:
		op := Op{"op": "set_parent", "target": x.SetParent.GetTarget()}
		setStr(op, "parent", x.SetParent.GetParent())
		return op, nil
	case *registryv1.Op_Merge:
		return Op{"op": "merge", "source": x.Merge.GetSource(), "target": x.Merge.GetTarget()}, nil
	case *registryv1.Op_Split:
		return splitOp(x.Split), nil
	case *registryv1.Op_Deprecate:
		op := Op{"op": "deprecate", "target": x.Deprecate.GetTarget()}
		setStr(op, "effective", x.Deprecate.GetEffective())
		return op, nil
	case *registryv1.Op_Restore:
		var elems []any
		if s := x.Restore.GetElementsJson(); s != "" {
			if err := json.Unmarshal([]byte(s), &elems); err != nil {
				return nil, err
			}
		}
		return Op{"op": "_restore", "remove": toAny(x.Restore.GetRemove()), "elements": elems}, nil
	case *registryv1.Op_Noop:
		return Op{"op": "_noop"}, nil
	}
	return nil, nil
}

// addPropertyOp converts an AddProperty.
func addPropertyOp(a *registryv1.AddProperty) Op {
	op := Op{"op": "add_property", "id": a.GetId(), "kind": kindName(a.GetKind()), "label": a.GetLabel(),
		"domain": a.GetDomain(), "range": a.GetRange()}
	if a.GetId() == "" {
		delete(op, "id")
	}
	setStr(op, "definition", a.GetDefinition())
	setList(op, "aliases", a.GetAliases())
	setStr(op, "cardinality", cardName(a.GetCardinality()))
	setStr(op, "inverse", a.GetInverse())
	setList(op, "enum_values", a.GetEnumValues())
	setStr(op, "unit", a.GetUnit())
	setValidity(op, a.GetValidity())
	return op
}

// splitOp converts a Split.
func splitOp(s *registryv1.Split) Op {
	parts := make([]any, len(s.GetInto()))
	for i, p := range s.GetInto() {
		part := map[string]any{"label": p.GetLabel()}
		setStr(part, "id", p.GetId())
		setStr(part, "definition", p.GetDefinition())
		parts[i] = part
	}
	op := Op{"op": "split", "source": s.GetSource(), "into": parts}
	if s.GetKeepSource() {
		op["keep_source"] = true
	}
	return op
}

// detailOp converts the ops that change one detail of an element, nil when the message holds none.
func detailOp(m *registryv1.Op) Op {
	switch x := m.GetOp().(type) {
	case *registryv1.Op_Rename:
		return Op{"op": "rename", "target": x.Rename.GetTarget(), "label": x.Rename.GetLabel()}
	case *registryv1.Op_SetDefinition:
		return Op{"op": "set_definition", "target": x.SetDefinition.GetTarget(),
			"definition": x.SetDefinition.GetDefinition()}
	case *registryv1.Op_AddAlias:
		return Op{"op": "add_alias", "target": x.AddAlias.GetTarget(), "alias": x.AddAlias.GetAlias()}
	case *registryv1.Op_RemoveAlias:
		return Op{"op": "remove_alias", "target": x.RemoveAlias.GetTarget(), "alias": x.RemoveAlias.GetAlias()}
	case *registryv1.Op_SetValidity:
		return setValidityOp(x.SetValidity)
	case *registryv1.Op_SetDomainRange:
		d := x.SetDomainRange
		op := Op{"op": "set_domain_range", "target": d.GetTarget()}
		setStr(op, "domain", d.GetDomain())
		setStr(op, "range", d.GetRange())
		if d.GetSetEnumValues() {
			op["enum_values"] = toAny(d.GetEnumValues())
		}
		return op
	case *registryv1.Op_SetCardinality:
		return Op{"op": "set_cardinality", "target": x.SetCardinality.GetTarget(),
			"cardinality": cardName(x.SetCardinality.GetCardinality())}
	case *registryv1.Op_SetDisjoint:
		return Op{"op": "set_disjoint", "a": x.SetDisjoint.GetA(), "b": x.SetDisjoint.GetB(),
			"value": x.SetDisjoint.GetValue()}
	case *registryv1.Op_SetKey:
		op := Op{"op": "set_key", "target": x.SetKey.GetTarget()}
		setStr(op, "property", x.SetKey.GetProperty())
		return op
	case *registryv1.Op_Lock:
		if x.Lock.GetLocked() {
			return Op{"op": "lock", "target": x.Lock.GetTarget()}
		}
		return Op{"op": "unlock", "target": x.Lock.GetTarget()}
	}
	return nil
}

// setValidityOp converts a SetValidity: a bound given is set, a bound cleared is set to null.
func setValidityOp(v *registryv1.SetValidity) Op {
	op := Op{"op": "set_validity", "target": v.GetTarget()}
	setValidity(op, v.GetValidity())
	if v.GetClearFrom() {
		op["valid_from"] = nil
	}
	if v.GetClearTo() {
		op["valid_to"] = nil
	}
	return op
}

// opToProto turns a logged op back into a message (unknown kinds become a no-op).
func opToProto(op Op) *registryv1.Op {
	m := &registryv1.Op{Effective: str(op, "effective")}
	if f, ok := toProtoFuncs[Kind(op)]; ok {
		f(op, m)
		return m
	}
	m.Op = &registryv1.Op_Noop{Noop: &registryv1.Noop{}}
	return m
}

var toProtoFuncs map[string]func(Op, *registryv1.Op)

// init fills the table of op-to-message conversions.
func init() {
	toProtoFuncs = map[string]func(Op, *registryv1.Op){
		"add_class": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_AddClass{AddClass: &registryv1.AddClass{Id: str(op, "id"), Label: str(op, "label"),
				Definition: str(op, "definition"), Aliases: strList(op, "aliases"), Parent: str(op, "parent"),
				Examples: strList(op, "examples"),
				Validity: validityMsg(optStr(op, "valid_from"), optStr(op, "valid_to"))}}
		},
		"add_property": addPropertyMsg,
		"rename": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_Rename{Rename: &registryv1.Rename{Target: str(op, "target"), Label: str(op, "label")}}
		},
		"set_definition": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetDefinition{SetDefinition: &registryv1.SetDefinition{Target: str(op, "target"),
				Definition: str(op, "definition")}}
		},
		"add_alias": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_AddAlias{AddAlias: &registryv1.Alias{Target: str(op, "target"),
				Alias: str(op, "alias")}}
		},
		"remove_alias": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_RemoveAlias{RemoveAlias: &registryv1.Alias{Target: str(op, "target"),
				Alias: str(op, "alias")}}
		},
		"set_parent": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetParent{SetParent: &registryv1.SetParent{Target: str(op, "target"),
				Parent: str(op, "parent")}}
		},
		"merge": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_Merge{Merge: &registryv1.Merge{Source: str(op, "source"), Target: str(op, "target")}}
		},
		"split":     splitMsg,
		"deprecate": deprecateMsg,
		"set_validity": func(op Op, m *registryv1.Op) {
			_, cf := op["valid_from"]
			_, ct := op["valid_to"]
			m.Op = &registryv1.Op_SetValidity{SetValidity: &registryv1.SetValidity{Target: str(op, "target"),
				Validity:  validityMsg(optStr(op, "valid_from"), optStr(op, "valid_to")),
				ClearFrom: cf && str(op, "valid_from") == "", ClearTo: ct && str(op, "valid_to") == ""}}
		},
		"set_domain_range": domainRangeMsg,
		"set_cardinality": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetCardinality{SetCardinality: &registryv1.SetCardinality{Target: str(op, "target"),
				Cardinality: cardMsg(str(op, "cardinality"))}}
		},
		"set_disjoint": func(op Op, m *registryv1.Op) {
			_, has := op["value"]
			m.Op = &registryv1.Op_SetDisjoint{SetDisjoint: &registryv1.SetDisjoint{A: str(op, "a"), B: str(op, "b"),
				Value: !has || truthy(op, "value")}}
		},
		"set_key": func(op Op, m *registryv1.Op) {
			m.Op = &registryv1.Op_SetKey{SetKey: &registryv1.SetKey{Target: str(op, "target"),
				Property: str(op, "property")}}
		},
		"lock":     lockMsg(true),
		"unlock":   lockMsg(false),
		"_restore": restoreMsg,
	}
}

// addPropertyMsg converts an add_property op.
func addPropertyMsg(op Op, m *registryv1.Op) {
	kind := registryv1.PropertyKind_PROPERTY_KIND_OBJECT
	if strOr(op, "kind", "object") == "data" {
		kind = registryv1.PropertyKind_PROPERTY_KIND_DATA
	}
	m.Op = &registryv1.Op_AddProperty{AddProperty: &registryv1.AddProperty{Id: str(op, "id"), Kind: kind,
		Label: str(op, "label"), Domain: str(op, "domain"), Range: str(op, "range"), Definition: str(op, "definition"),
		Aliases: strList(op, "aliases"), Cardinality: cardMsg(str(op, "cardinality")), Inverse: str(op, "inverse"),
		EnumValues: strList(op, "enum_values"), Unit: str(op, "unit"),
		Validity: validityMsg(optStr(op, "valid_from"), optStr(op, "valid_to"))}}
}

// splitMsg converts a split op.
func splitMsg(op Op, m *registryv1.Op) {
	parts, _ := op["into"].([]any)
	s := &registryv1.Split{Source: str(op, "source"), KeepSource: truthy(op, "keep_source")}
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		s.Into = append(s.Into, &registryv1.SplitPart{Id: str(pm, "id"), Label: str(pm, "label"),
			Definition: str(pm, "definition")})
	}
	m.Op = &registryv1.Op_Split{Split: s}
}

// deprecateMsg converts a deprecate op.
func deprecateMsg(op Op, m *registryv1.Op) {
	m.Op = &registryv1.Op_Deprecate{Deprecate: &registryv1.Deprecate{Target: str(op, "target"),
		Effective: str(op, "effective")}}
}

// domainRangeMsg converts a set_domain_range op.
func domainRangeMsg(op Op, m *registryv1.Op) {
	_, has := op["enum_values"]
	m.Op = &registryv1.Op_SetDomainRange{SetDomainRange: &registryv1.SetDomainRange{Target: str(op, "target"),
		Domain: str(op, "domain"), Range: str(op, "range"), EnumValues: strList(op, "enum_values"),
		SetEnumValues: has}}
}

// lockMsg converts a lock or unlock op.
func lockMsg(locked bool) func(Op, *registryv1.Op) {
	return func(op Op, m *registryv1.Op) {
		m.Op = &registryv1.Op_Lock{Lock: &registryv1.Lock{Target: str(op, "target"), Locked: locked}}
	}
}

// restoreMsg converts a _restore op.
func restoreMsg(op Op, m *registryv1.Op) {
	b, _ := json.Marshal(op["elements"])
	m.Op = &registryv1.Op_Restore{Restore: &registryv1.Restore{Remove: strList(op, "remove"), ElementsJson: string(b)}}
}

// cardMsg is the cardinality of an op name.
func cardMsg(s string) registryv1.Cardinality {
	switch s {
	case "one":
		return registryv1.Cardinality_CARDINALITY_ONE
	case "many":
		return registryv1.Cardinality_CARDINALITY_MANY
	}
	return registryv1.Cardinality_CARDINALITY_UNSPECIFIED
}

// validityMsg writes a valid interval, nil when unbounded on both sides.
func validityMsg(from, to *string) *commonv1.Validity {
	if basic.Deref(from) == "" && basic.Deref(to) == "" {
		return nil
	}
	return &commonv1.Validity{From: timestamp(basic.Deref(from)), To: timestamp(basic.Deref(to))}
}

// statusMsg is the status of an element.
func statusMsg(s string) registryv1.Status {
	switch s {
	case "accepted":
		return registryv1.Status_STATUS_ACCEPTED
	case "deprecated":
		return registryv1.Status_STATUS_DEPRECATED
	}
	return registryv1.Status_STATUS_UNSPECIFIED
}

// originMsg is the origin of an element.
func originMsg(s string) registryv1.Origin {
	switch s {
	case "agent":
		return registryv1.Origin_ORIGIN_AGENT
	case "human":
		return registryv1.Origin_ORIGIN_HUMAN
	case "seed":
		return registryv1.Origin_ORIGIN_SEED
	}
	return registryv1.Origin_ORIGIN_UNSPECIFIED
}

// reviewMsg is a review tag as the common enum.
func reviewMsg(tag string) commonv1.ReviewStatus {
	v, ok := commonv1.ReviewStatus_value["REVIEW_STATUS_"+strings.ToUpper(tag)]
	if !ok {
		return commonv1.ReviewStatus_REVIEW_STATUS_UNSPECIFIED
	}
	return commonv1.ReviewStatus(v)
}

// ontologyReview is the review tag the ontology view shows: the tag set, else reviewed for what a person or the
// seed made and unreviewed for what an agent made.
func ontologyReview(id, origin string, tags map[string]ReviewTag) commonv1.ReviewStatus {
	if t, ok := tags[id]; ok {
		return reviewMsg(t.Tag)
	}
	if origin == "human" || origin == "seed" {
		return commonv1.ReviewStatus_REVIEW_STATUS_REVIEWED
	}
	return commonv1.ReviewStatus_REVIEW_STATUS_UNREVIEWED
}

// classMsg writes a class.
func classMsg(c *ClassDef, tags map[string]ReviewTag) *registryv1.ClassDef {
	return &registryv1.ClassDef{Id: c.ID, Label: c.Label, Definition: c.Definition, Aliases: c.Aliases,
		Parent: basic.Deref(c.Parent), Status: statusMsg(c.Status), Origin: originMsg(c.Origin), Locked: c.Locked,
		DisjointWith: c.DisjointWith, Key: basic.Deref(c.Key), Examples: c.Examples,
		MergedInto: basic.Deref(c.MergedInto),
		Validity:   validityMsg(c.ValidFrom, c.ValidTo), Review: ontologyReview(c.ID, c.Origin, tags)}
}

// propertyMsg writes a property.
func propertyMsg(p *PropertyDef, tags map[string]ReviewTag) *registryv1.PropertyDef {
	kind := registryv1.PropertyKind_PROPERTY_KIND_OBJECT
	if p.Kind == "data" {
		kind = registryv1.PropertyKind_PROPERTY_KIND_DATA
	}
	return &registryv1.PropertyDef{Id: p.ID, Kind: kind, Label: p.Label, Domain: p.Domain, Range: p.Range,
		Definition: p.Definition, Aliases: p.Aliases, Cardinality: cardMsg(p.Cardinality),
		Inverse:    basic.Deref(p.Inverse),
		EnumValues: p.EnumValues, Unit: basic.Deref(p.Unit), Status: statusMsg(p.Status), Origin: originMsg(p.Origin),
		Locked: p.Locked, MergedInto: basic.Deref(p.MergedInto), Validity: validityMsg(p.ValidFrom, p.ValidTo),
		Review: ontologyReview(p.ID, p.Origin, tags)}
}
