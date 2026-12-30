// Labellings: what people start to have a language model label the documents. Nothing starts by itself, because it is a
// call for every few documents. Somebody sees the number of calls first and sets the most there may be. New documents
// wait until somebody has the labelling go on.

package clusters

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

const (
	// LabelKind is the kind of the jobs that have a language model label documents.
	LabelKind = "clusters.label"

	mostCriterion  = 300 // characters
	mostStart      = 100 // labels to start with
	mostCalls      = 10000
	mostLabellings = 20 // of a namespace

	running = "running"
	stopped = "stopped"
	done    = "done"
)

// canLabel tells whether a language model could label documents here.
func (s *Service) canLabel(ctx context.Context) bool {
	return s.canAsk(ctx, LabelStep) && s.canAsk(ctx, DraftStep)
}

// PlanLabels counts the calls that labelling all documents takes.
func (s *Service) PlanLabels(ctx context.Context, sc scope.Scope, m *pb.PlanLabellingRequest) (*pb.LabellingPlan,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	if !s.canLabel(ctx) {
		return &pb.LabellingPlan{Missing: "No language model is set up for this here. Set one up in the settings"}, nil
	}
	x := &sight{s: s, st: st}
	if err := x.catchUp(ctx); err != nil {
		return nil, err
	}
	how, _, err := choose(ctx, s, labellers, LabelStep, true)
	if err != nil {
		return nil, err
	}
	n, err := st.Count(ctx, places, expr.Ne("wording", ""))
	if err != nil {
		return nil, err
	}
	left, err := unlabelled(ctx, st, "", m.EveryDocument)
	if err != nil {
		return nil, err
	}
	return &pb.LabellingPlan{Documents: basic.Int32(n), Texts: basic.Int32(len(left)),
		Calls: basic.Int32(callsFor(how.Sizes(), len(left)))}, nil
}

// callsFor is how many calls some texts take, with the one that proposes labels and the one that tidies them.
func callsFor(z labelSizes, texts int) int {
	if texts == 0 {
		return 0
	}
	calls := (texts+z.AtOnce-1)/z.AtOnce + 1
	if z.Sample > 0 {
		calls++
	}
	return calls
}

// unlabelled are the texts that a labelling has not read, or all when there is no labelling.
func unlabelled(ctx context.Context, st *store.Store, labelling string, each bool) ([]string, error) {
	all, err := st.Distinct(ctx, places, expr.Ne("wording", ""), textColumn(each))
	if err != nil {
		return nil, err
	}
	left := make(map[string]bool, len(all))
	for v := range all {
		if s, ok := v.(string); ok {
			left[s] = true
		}
	}
	if labelling != "" {
		err = pages(ctx, st, tagged, expr.Eq("labelling", labelling), func(rows []store.Row) error {
			for _, r := range rows {
				delete(left, store.Str(r, "text"))
			}
			return nil
		})
	}
	return sortedKeys(left), err
}

// StartLabels starts a labelling.
func (s *Service) StartLabels(ctx context.Context, sc scope.Scope, m *pb.StartLabellingRequest,
	by *commonv1.Author) (*pb.Labelling, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	criterion, start, err := s.checked(ctx, m)
	if err != nil {
		return nil, err
	}
	if n, err := st.Count(ctx, labellings, nil); err != nil || n >= mostLabellings {
		if err == nil {
			err = fault.Invalid("there are %d labellings already. Delete one that you no longer need", n)
		}
		return nil, err
	}
	id := ""
	err = st.InTx(ctx, func(ctx context.Context) error {
		id, err = st.Insert(ctx, labellings, store.Row{"criterion": criterion, "many": int64(m.Groups),
			"each": m.EveryDocument, "max_calls": int64(m.MaxCalls), "calls": int64(0), "texts": int64(0),
			"left_over": int64(0), "step": int64(-1), "state": running, "note": "", "drafted": len(start) > 0,
			"grown": len(start) > 1, "seq": int64(0), "author_kind": store.AuthorKind(by), "author": by.GetId(),
			"at": nil})
		if err != nil {
			return err
		}
		return st.InsertMany(ctx, tags, tagRows(id, start))
	})
	if err != nil {
		return nil, err
	}
	if err := s.fileLabels(ctx, sc, id, "start"); err != nil {
		return nil, err
	}
	return s.labelling(ctx, st, id)
}

// checked reads what somebody asks for.
func (s *Service) checked(ctx context.Context, m *pb.StartLabellingRequest) (string, []tag, error) {
	criterion := strings.Join(strings.Fields(m.Criterion), " ")
	switch {
	case !s.canLabel(ctx):
		return "", nil, fault.Invalid("no language model is set up for this here. Set one up in the settings")
	case len([]rune(criterion)) > mostCriterion:
		return "", nil, fault.Invalid("criterion can have at most %d characters", mostCriterion)
	case m.Groups < 0 || m.Groups > mostTopics:
		return "", nil, fault.Invalid("groups must be from 1 to %d, or 0 for as many as fit", mostTopics)
	case m.MaxCalls < 1 || m.MaxCalls > mostCalls:
		return "", nil, fault.Invalid("max_calls must be from 1 to %d. PlanLabelling says how many it takes",
			mostCalls)
	case len(m.Labels) > mostStart:
		return "", nil, fault.Invalid("start with at most %d labels", mostStart)
	}
	var start []tag
	seen := map[string]bool{"": true}
	for _, name := range m.Labels {
		if t := (tag{Name: name}).cut(); !seen[t.key()] {
			seen[t.key()], start = true, append(start, t)
		}
	}
	return criterion, start, nil
}

// tagRows are the rows of labels.
func tagRows(labelling string, all []tag) []store.Row {
	out := make([]store.Row, len(all))
	for i, t := range all {
		out[i] = store.Row{"labelling": labelling, "name": t.Name, "about": t.About, "parent": "", "made": false}
	}
	return out
}

// labelJob is what a job of a labelling is told.
type labelJob struct {
	ID string `json:"id"`
}

// fileLabels files a job that goes on with a labelling.
func (s *Service) fileLabels(ctx context.Context, sc scope.Scope, id, why string) error {
	raw, err := json.Marshal(labelJob{id})
	if err != nil {
		return err
	}
	return jobs.Once(ctx, s.Jobs, sc, jobs.Job{Kind: LabelKind, DedupeKey: id + " " + why, Payload: raw})
}

// ChangeLabels stops a labelling or has it go on.
func (s *Service) ChangeLabels(ctx context.Context, sc scope.Scope, m *pb.ChangeLabellingRequest) (*pb.Labelling,
	error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	r, err := st.Get(ctx, labellings, m.Id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fault.NotFound("there is no labelling %s", m.Id)
	}
	set := store.Row{"state": stopped, "note": ""}
	if !m.Stop {
		most := store.Int(r, "calls") + int64(m.MoreCalls)
		if m.MoreCalls < 1 || most > mostCalls {
			return nil, fault.Invalid("more_calls must be at least 1, and all calls together at most %d",
				mostCalls)
		}
		if !s.canLabel(ctx) {
			return nil, fault.Invalid("no language model is set up for this here. Set one up in the settings")
		}
		set = store.Row{"state": running, "note": "", "max_calls": most}
	}
	if _, err := st.Update(ctx, labellings, expr.Eq("id", m.Id), "", set); err != nil {
		return nil, err
	}
	if !m.Stop {
		if err := s.fileLabels(ctx, sc, m.Id, strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
			return nil, err
		}
	}
	return s.labelling(ctx, st, m.Id)
}

// DeleteLabels forgets a labelling with its labels.
func (s *Service) DeleteLabels(ctx context.Context, sc scope.Scope, id string) error {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return err
	}
	return st.InTx(ctx, func(ctx context.Context) error {
		n, err := st.Delete(ctx, labellings, expr.Eq("id", id))
		if err != nil {
			return err
		}
		if n == 0 {
			return fault.NotFound("there is no labelling %s", id)
		}
		if _, err := st.Delete(ctx, tags, expr.Eq("labelling", id)); err != nil {
			return err
		}
		_, err = st.Delete(ctx, tagged, expr.Eq("labelling", id))
		return err
	})
}

// labelling reads one labelling.
func (s *Service) labelling(ctx context.Context, st *store.Store, id string) (*pb.Labelling, error) {
	r, err := st.Get(ctx, labellings, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fault.NotFound("there is no labelling %s", id)
	}
	n, err := st.Count(ctx, tags, expr.And(expr.Eq("labelling", id), expr.Eq("parent", "")))
	return labellingOf(r, n), err
}

// labellingOf writes a row as a message.
func labellingOf(r store.Row, labels int) *pb.Labelling {
	state := map[string]pb.LabellingState{running: pb.LabellingState_LABELLING_STATE_RUNNING,
		done: pb.LabellingState_LABELLING_STATE_DONE, stopped: pb.LabellingState_LABELLING_STATE_STOPPED}
	number := func(col string) int32 { return basic.Int32(int(store.Int(r, col))) }
	return &pb.Labelling{Id: store.Str(r, "id"), Criterion: store.Str(r, "criterion"), Groups: number("many"),
		EveryDocument: store.Bool(r, "each"), MaxCalls: number("max_calls"), Calls: number("calls"),
		Texts: number("texts"), Left: number("left_over"), Labels: basic.Int32(labels),
		State: state[store.Str(r, "state")],
		Note:  store.Str(r, "note"), Author: store.AuthorOf(r), CreatedAt: bitemporal.Stamp(store.Str(r, "created_at"))}
}

// ListLabels lists the labellings. It counts the new documents of those that are done, and has one go on whose job was
// lost.
func (s *Service) ListLabels(ctx context.Context, sc scope.Scope) (*pb.ListLabellingsResponse, error) {
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	known, err := stateOf(ctx, st)
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, labellings, store.Query{Order: newestFirst})
	if err != nil {
		return nil, err
	}
	out := &pb.ListLabellingsResponse{}
	for _, r := range rows {
		id := store.Str(r, "id")
		switch {
		case store.Str(r, "state") == running:
			if at := bitemporal.Moment(store.Str(r, "at")); !at.IsZero() && time.Since(at) > silent {
				err = s.fileLabels(ctx, sc, id, "lost "+store.Str(r, "at"))
			}
		case known != nil && known.step != store.Int(r, "step"):
			err = recount(ctx, st, r, known.step)
		}
		if err != nil {
			return nil, err
		}
		one, err := s.labelling(ctx, st, id)
		if err != nil {
			return nil, err
		}
		out.Labellings = append(out.Labellings, one)
	}
	return out, nil
}

// traffic is what came and went with a step: documents, for the labellings that read each by itself, and wordings.
type traffic struct {
	docs, gone     []string
	wordings, lost []string
}

// unread counts what a step means for the labellings that are up to date and have no job at work: how many texts they
// have yet to read. The others are counted when somebody looks at them.
func (t *taker) unread(ctx context.Context, x traffic, step int64) error {
	current := expr.And(expr.Ne("state", running), expr.IsNull("at"), expr.In("step", step-1, step))
	rows, err := t.st.Rows(ctx, labellings, store.Query{Where: current, Cols: []string{"id", "each", "left_over"}})
	if err != nil {
		return err
	}
	for _, r := range rows {
		id, come, gone := store.Str(r, "id"), x.wordings, x.lost
		if store.Bool(r, "each") {
			come, gone = x.docs, x.gone
		}
		more, err := unreadOf(ctx, t.st, id, come)
		if err != nil {
			return err
		}
		less, err := unreadOf(ctx, t.st, id, gone)
		if err != nil {
			return err
		}
		if _, err := t.st.Update(ctx, labellings, expr.Eq("id", id), "", store.Row{"step": step,
			"left_over": max(0, store.Int(r, "left_over")+more-less)}); err != nil {
			return err
		}
	}
	return nil
}

// unreadOf is how many of some texts a labelling has not read.
func unreadOf(ctx context.Context, st *store.Store, labelling string, some []string) (int64, error) {
	left := int64(len(some))
	for part := range slices.Chunk(some, pageSize) {
		ids := make([]string, len(part))
		for i, s := range part {
			ids[i] = taggedID(labelling, s)
		}
		n, err := st.Count(ctx, tagged, expr.In("id", ids...))
		if err != nil {
			return 0, err
		}
		left -= int64(n)
	}
	return left, nil
}

// recount counts what a labelling has not read.
func recount(ctx context.Context, st *store.Store, r store.Row, step int64) error {
	left, err := unlabelled(ctx, st, store.Str(r, "id"), store.Bool(r, "each"))
	if err != nil {
		return err
	}
	_, err = st.Update(ctx, labellings, expr.Eq("id", store.Str(r, "id")), "",
		store.Row{"left_over": int64(len(left)), "step": step})
	return err
}
