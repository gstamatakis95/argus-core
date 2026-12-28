// Qualified value shapes: how many values have to conform to a shape.

package shacl

import (
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// qualified is a qualified value shape. A limit that is not given is negative.
type qualified struct {
	shape    *Shape
	siblings []*Shape
	min, max int
}

// readQualified reads sh:qualifiedValueShape with its counts. Its two counts are components of their own, so the
// constraints are added to the shape here.
func readQualified(p *parser, s *Shape, id rdf.Term) (checker, error) {
	q := &qualified{}
	var err error
	if q.shape, err = p.shape(id); err != nil {
		return nil, err
	}
	if q.min, err = p.limit(s, "qualifiedMinCount"); err != nil {
		return nil, err
	}
	if q.max, err = p.limit(s, "qualifiedMaxCount"); err != nil {
		return nil, err
	}
	if q.min < 0 && q.max < 0 {
		return nil, problem("sh:qualifiedValueShape of %s has no count", name(s.ID))
	}
	apart, err := p.flag(s.ID, "qualifiedValueShapesDisjoint")
	if err != nil {
		return nil, err
	}
	if apart {
		if q.siblings, err = p.siblings(s, id); err != nil {
			return nil, err
		}
	}
	if q.min >= 0 {
		s.constraints = append(s.constraints, constraint{name: "QualifiedMinCount", check: q.least})
	}
	if q.max >= 0 {
		s.constraints = append(s.constraints, constraint{name: "QualifiedMaxCount", check: q.most})
	}
	return nil, nil
}

// limit reads a count that may be missing, and is negative then.
func (p *parser) limit(s *Shape, param string) (int, error) {
	t, err := p.one(s.ID, param)
	if t == nil || err != nil {
		return -1, err
	}
	return count(s, *t, param)
}

// siblings are the other qualified value shapes of the property shapes next to this one.
func (p *parser) siblings(s *Shape, own rdf.Term) ([]*Shape, error) {
	var ids []rdf.Term
	for _, parent := range p.g.Subjects(sh("property"), s.ID) {
		for _, q := range p.g.Objects(parent, sh("property")) {
			ids = append(ids, p.g.Objects(q, sh("qualifiedValueShape"))...)
		}
	}
	var out []*Shape
	for _, id := range unique(ids) {
		if id == own {
			continue
		}
		q, err := p.shape(id)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// matching counts the values that conform to the shape and to none of its siblings.
func (q *qualified) matching(v *run, values []rdf.Term) (int, error) {
	n := 0
	for _, x := range values {
		ok, err := v.conforms(q.shape, x)
		if err != nil {
			return 0, err
		}
		if !ok {
			continue
		}
		others, err := v.matching(q.siblings, x)
		if err != nil {
			return 0, err
		}
		if others == 0 {
			n++
		}
	}
	return n, nil
}

// least checks sh:qualifiedMinCount.
func (q *qualified) least(v *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
	n, err := q.matching(v, values)
	if err != nil || n >= q.min {
		return nil, err
	}
	return []finding{{message: fmt.Sprintf("%d values conform to %s, and at least %d have to", n,
		name(q.shape.ID), q.min)}}, nil
}

// most checks sh:qualifiedMaxCount.
func (q *qualified) most(v *run, _ rdf.Term, values []rdf.Term) ([]finding, error) {
	n, err := q.matching(v, values)
	if err != nil || n <= q.max {
		return nil, err
	}
	return []finding{{message: fmt.Sprintf("%d values conform to %s, and at most %d may", n, name(q.shape.ID),
		q.max)}}, nil
}
