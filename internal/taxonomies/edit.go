// Changing a tree. A change is a list of steps that are made in memory first, where each is checked, and then written
// together. So one with a wrong step changes nothing, and a preview is the same work without the writing.

package taxonomies

import (
	"context"
	"fmt"
	"slices"
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	mostSubjects = 5000 // of one taxonomy
	labelLong    = 200  // the characters of a name
	newPrefix    = "new:"
)

// edit is a change in the making. rows are the subjects as they will be.
type edit struct {
	tax     string
	by      *commonv1.Author
	rows    map[string]store.Row
	order   []string
	fresh   map[string]string // the ids of new subjects by their folded names
	changed map[string]bool
	gone    []passed // the subjects that went, in their order
	learn   map[string][]string
	done    []string // what was done, in words
}

// passed is a subject that went, and the one that took over what it had, empty for none.
type passed struct{ from, into string }

// begin reads a tree to change it.
func begin(ctx context.Context, st *store.Store, tax string, by *commonv1.Author) (*edit, error) {
	rows, err := st.Rows(ctx, subjects, store.Query{Where: of(tax), Order: byAge})
	if err != nil {
		return nil, err
	}
	e := &edit{tax: tax, by: by, rows: map[string]store.Row{}, fresh: map[string]string{}, changed: map[string]bool{},
		learn: map[string][]string{}}
	for _, r := range rows {
		id := store.Str(r, "id")
		e.rows[id], e.order = r, append(e.order, id)
	}
	return e, nil
}

// steps makes steps, one after the other.
func (e *edit) steps(ctx context.Context, steps []*pb.Step) error {
	for _, x := range steps {
		var err error
		switch x := x.GetStep().(type) {
		case *pb.Step_Add:
			err = e.add(ctx, x.Add)
		case *pb.Step_Edit:
			err = e.edit(x.Edit)
		case *pb.Step_Move:
			err = e.move(x.Move)
		case *pb.Step_Merge:
			err = e.merge(x.Merge)
		case *pb.Step_Remove:
			err = e.remove(x.Remove.GetId())
		default:
			err = fault.Invalid("A step must be one of add, edit, move, merge and remove")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// find is a subject by its id, or by "new:" and its name for one that an earlier step added.
func (e *edit) find(id string) (string, store.Row, error) {
	if name, ok := strings.CutPrefix(id, newPrefix); ok {
		id = e.fresh[foldName(name)]
	}
	r := e.rows[id]
	if r == nil {
		return "", nil, fault.NotFound("There is no subject %s in this taxonomy", id)
	}
	return id, r, nil
}

// foldName is a name as subjects are told apart by: without regard to case, accents and the number of spaces.
func foldName(name string) string { return textutil.Fold(strings.Join(strings.Fields(name), " ")) }

// parent is the id of a subject that something goes under, empty for the top.
func (e *edit) parent(id string) (string, error) {
	if id == "" {
		return "", nil
	}
	id, _, err := e.find(id)
	return id, err
}

// free checks a name: it is there, not too long, and no subject beside it has it.
func (e *edit) free(label, parent, self string) (string, error) {
	label = strings.Join(strings.Fields(label), " ")
	if label == "" {
		return "", fault.Invalid("A subject needs a name")
	}
	if len([]rune(label)) > labelLong {
		return "", fault.Invalid("The name of a subject has at most %d characters", labelLong)
	}
	for _, id := range e.order {
		r := e.rows[id]
		if r != nil && id != self && store.Str(r, "parent_id") == parent &&
			textutil.Fold(store.Str(r, "label")) == textutil.Fold(label) {
			return "", fault.Invalid("There is a subject %s in this place already", label)
		}
	}
	return label, nil
}

// touch marks a subject as changed, and as a person's when a person changes it.
func (e *edit) touch(id string) {
	e.changed[id] = true
	if kindOf(e.by) == person {
		e.rows[id]["by_person"] = true
	}
}

// add adds a subject.
func (e *edit) add(ctx context.Context, x *pb.AddSubject) error {
	parent, err := e.parent(x.GetParentId())
	if err != nil {
		return err
	}
	label, err := e.free(x.GetLabel(), parent, "")
	if err != nil {
		return err
	}
	if len(e.rows) >= mostSubjects {
		return fault.Invalid("A taxonomy has at most %d subjects", mostSubjects)
	}
	id := textutil.NewIDIn(ctx, "sbj")
	e.rows[id] = store.Row{"id": id, "taxonomy_id": e.tax, "parent_id": parent, "label": label,
		"other_names": names(x.GetOtherNames(), label), "definition": strings.TrimSpace(x.GetDefinition()),
		"absorbed": []any{}, "without": []any{}, "by_person": kindOf(e.by) == person, "author_kind": kindOf(e.by),
		"author":     e.by.GetId(),
		"created_at": store.NowOf(ctx)}
	e.order = append(e.order, id)
	e.fresh[textutil.Fold(label)] = id
	e.learn[id] = x.GetLearnFrom()
	e.changed[id] = true
	e.say("Add %s", e.path(id))
	return nil
}

// names are other names, each once and none the name itself.
func names(others []string, label string) []any {
	seen, out := map[string]bool{textutil.Fold(label): true}, []any{}
	for _, o := range others {
		o = strings.Join(strings.Fields(o), " ")
		if key := textutil.Fold(o); o != "" && !seen[key] {
			seen[key] = true
			out = append(out, o)
		}
	}
	return out
}

// edit changes what a subject is called and how it is described.
func (e *edit) edit(x *pb.EditSubject) error {
	id, r, err := e.find(x.GetId())
	if err != nil {
		return err
	}
	was := store.Str(r, "label")
	if x.Label != nil {
		label, err := e.free(x.GetLabel(), store.Str(r, "parent_id"), id)
		if err != nil {
			return err
		}
		r["label"] = label
	}
	if x.Definition != nil {
		r["definition"] = strings.TrimSpace(x.GetDefinition())
	}
	others := store.Strings(r, "other_names")
	if x.GetSetOtherNames() || len(x.GetOtherNames()) > 0 {
		others = x.GetOtherNames()
	}
	r["other_names"] = names(others, store.Str(r, "label"))
	words := x.GetSetWithoutWords() || len(x.GetWithoutWords()) > 0
	if words {
		r["without"] = names(textutil.Words(strings.Join(x.GetWithoutWords(), " ")), "")
	}
	e.touch(id)
	switch now := store.Str(r, "label"); {
	case now != was:
		e.say("Rename %s to %s", was, now)
	case words && len(store.Strings(r, "without")) > 0:
		e.say("Find %s without %s", was, strings.Join(store.Strings(r, "without"), ", "))
	case words:
		e.say("Find %s by all its words", was)
	default:
		e.say("Describe %s", was)
	}
	return nil
}

// above tells whether a subject is another one or somewhere above it.
func (e *edit) above(id, other string) bool {
	for n := 0; other != "" && n <= len(e.rows); n++ {
		if other == id {
			return true
		}
		other = store.Str(e.rows[other], "parent_id")
	}
	return false
}

// sound refuses a tree in which a subject is above itself, or two in one place have one name. An undo can make one,
// because it puts single subjects back while others were changed after them.
func (e *edit) sound() error {
	beside := map[[2]string]bool{}
	for _, id := range e.order {
		r := e.rows[id]
		if up := store.Str(r, "parent_id"); e.rows[up] != nil && e.above(id, up) {
			return fault.Invalid("Undo the later changes first: %s would be under itself", store.Str(r, "label"))
		}
		at := [2]string{store.Str(r, "parent_id"), foldName(store.Str(r, "label"))}
		if beside[at] {
			return fault.Invalid("Undo the later changes first, or rename one: there would be two subjects %s in "+
				"one place", store.Str(r, "label"))
		}
		beside[at] = true
	}
	return nil
}

// move puts a subject with all under it somewhere else.
func (e *edit) move(x *pb.MoveSubject) error {
	id, r, err := e.find(x.GetId())
	if err != nil {
		return err
	}
	parent, err := e.parent(x.GetParentId())
	if err != nil {
		return err
	}
	if e.above(id, parent) {
		return fault.Invalid("%s cannot be moved under itself", store.Str(r, "label"))
	}
	if _, err := e.free(store.Str(r, "label"), parent, id); err != nil {
		return err
	}
	r["parent_id"] = parent
	e.touch(id)
	if parent == "" {
		e.say("Move %s to the top", store.Str(r, "label"))
	} else {
		e.say("Move %s under %s", store.Str(r, "label"), e.path(parent))
	}
	return nil
}

// merge makes subjects part of another one.
func (e *edit) merge(x *pb.MergeSubjects) error {
	into, target, err := e.find(x.GetInto())
	if err != nil {
		return err
	}
	if len(x.GetIds()) == 0 {
		return fault.Invalid("A merge needs the subjects to merge")
	}
	for _, from := range x.GetIds() {
		from, r, err := e.find(from)
		if err != nil {
			return err
		}
		if from == into {
			continue
		}
		if e.above(from, into) {
			target["parent_id"] = store.Str(r, "parent_id")
		}
		label := store.Str(r, "label")
		target["other_names"] = names(append(append(store.Strings(target, "other_names"), label),
			store.Strings(r, "other_names")...), store.Str(target, "label"))
		target["absorbed"] = anys(append(append(store.Strings(target, "absorbed"), from),
			store.Strings(r, "absorbed")...))
		e.lift(from, into)
		e.gone = append(e.gone, passed{from, into})
		e.touch(into)
		e.say("Merge %s into %s", label, store.Str(target, "label"))
	}
	return nil
}

// remove takes a subject out. Those under it move up.
func (e *edit) remove(id string) error {
	id, r, err := e.find(id)
	if err != nil {
		return err
	}
	e.say("Remove %s", store.Str(r, "label"))
	e.lift(id, store.Str(r, "parent_id"))
	e.gone = append(e.gone, passed{id, ""})
	return nil
}

// lift puts the subjects under one somewhere else and takes it out. One whose name is taken there gets a number.
func (e *edit) lift(from, to string) {
	for _, id := range e.order {
		r := e.rows[id]
		if r == nil || id == to || store.Str(r, "parent_id") != from {
			continue
		}
		label := store.Str(r, "label")
		for i := 2; ; i++ {
			if _, err := e.free(store.Str(r, "label"), to, id); err == nil {
				break
			}
			r["label"] = label + " " + expr.Format(i)
		}
		r["parent_id"] = to
		e.changed[id] = true
	}
	delete(e.rows, from)
	delete(e.changed, from)
	e.order = slices.DeleteFunc(e.order, func(id string) bool { return id == from })
}

// path is a subject with those above it, in words.
func (e *edit) path(id string) string {
	var out []string
	for n := 0; id != "" && n <= len(e.rows); n++ {
		out = append(out, store.Str(e.rows[id], "label"))
		id = store.Str(e.rows[id], "parent_id")
	}
	slices.Reverse(out)
	return strings.Join(out, " > ")
}

// say notes what a step did.
func (e *edit) say(format string, args ...any) {
	e.done = append(e.done, fmt.Sprintf(format, args...))
}

// title is what the change did, in a sentence.
func (e *edit) title() string {
	if len(e.done) > 3 {
		return strings.Join(e.done[:3], ", ") + " and " + expr.Format(len(e.done)-3) + " more"
	}
	return strings.Join(e.done, ", ")
}

// people tells whether the change touches a subject that a person made or changed.
func (e *edit) people(ctx context.Context, st *store.Store) (bool, error) {
	ids := make([]string, 0, len(e.changed)+len(e.gone))
	for id := range e.changed {
		ids = append(ids, id, store.Str(e.rows[id], "parent_id"))
	}
	for _, g := range e.gone {
		ids = append(ids, g.from)
	}
	n, err := st.Count(ctx, subjects, of(e.tax, expr.In("id", ids...), expr.Eq("by_person", true)))
	return n > 0, err
}

// write stores the change.
func (e *edit) write(ctx context.Context, st *store.Store) error {
	for _, g := range e.gone {
		if _, err := st.Delete(ctx, subjects, expr.Eq("id", g.from)); err != nil {
			return err
		}
		if err := passOn(ctx, st, e.tax, g.from, g.into); err != nil {
			return err
		}
	}
	var added []store.Row
	for _, id := range e.order {
		r := e.rows[id]
		if !e.changed[id] {
			continue
		}
		if _, isNew := e.learn[id]; isNew {
			added = append(added, r)
			continue
		}
		vals := store.Row{}
		for _, c := range []string{"parent_id", "label", "other_names", "definition", "absorbed", "without",
			"by_person"} {
			vals[c] = r[c]
		}
		if _, err := st.Update(ctx, subjects, expr.Eq("id", id), "", vals); err != nil {
			return err
		}
	}
	return st.InsertMany(ctx, subjects, added)
}

// passOn gives what people decided about the documents of a subject to the one that took it over, or drops it.
func passOn(ctx context.Context, st *store.Store, tax, from, into string) error {
	where := of(tax, expr.Eq("subject_id", from))
	if into == "" {
		_, err := st.Delete(ctx, choices, where)
		return err
	}
	_, err := st.Update(ctx, choices, where, "", store.Row{"subject_id": into})
	return err
}

// anys is a list as JSON columns take it.
func anys(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
