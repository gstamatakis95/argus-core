// Labels that a language model gives documents. A labeller first reads a sample and proposes labels, then sorts the
// documents a few at a time: each gets a label that is there already, a new one or none. The list of labels grows on
// the way. At the end the labels that say nearly the same are put together. A person says what to look at, such as
// the root cause. How it is done is a stage of internal/kit/algo, so that another way can take its place.

package clusters

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/record"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// LabelStep is the step of the LLM Gateway that gives documents their labels.
	LabelStep = "label_documents"
	// DraftStep is the step that proposes labels and puts them together at the end. It reads little and decides much.
	DraftStep = "draft_labels"

	mostLabelName = 60 // characters
	mostTidied    = 600
)

// wanted is what a person asked for.
type wanted struct {
	Criterion string // what to group by, empty for what the documents are about
	Groups    int    // about how many groups there should be, 0 for as many as fit
}

// tag is a label as a labeller is told about it.
type tag struct {
	Name  string `json:"name"`
	About string `json:"about"`
}

// choice is what a labeller says about a text: a label from the list, counted from 1, or a new one. Neither is none.
type choice struct {
	Label int
	New   tag
}

// bundle is some labels that belong together, with the name they have as one.
type bundle struct {
	tag
	Labels []int `json:"labels"`
}

// labelSizes are the numbers of a labeller.
type labelSizes struct {
	AtOnce     int     `json:"at_once"`    // texts of one call
	Sample     int     `json:"sample"`     // texts that the first labels are proposed from
	Chars      int     `json:"chars"`      // of a text
	Candidates int     `json:"candidates"` // labels shown for each text, once there are too many to show all
	Shown      int     `json:"shown"`      // labels that are all shown
	Same       float64 `json:"same"`       // how alike a new label is to one there is to be the same
	Workers    int     `json:"workers"`    // calls at the same time
}

// Check refuses numbers that make no sense or cost too much.
func (z labelSizes) Check() error {
	between := func(v, from, to int) bool { return v >= from && v <= to }
	switch {
	case !between(z.AtOnce, 1, 100):
		return errors.New("at_once must be between 1 and 100")
	case !between(z.Sample, 0, 500):
		return errors.New("sample must be between 0 and 500")
	case !between(z.Chars, 50, 20000):
		return errors.New("chars must be between 50 and 20000")
	case !between(z.Candidates, 1, 50) || !between(z.Shown, 1, 1000):
		return errors.New("candidates must be between 1 and 50, and shown between 1 and 1000")
	case !between(z.Workers, 1, 32):
		return errors.New("workers must be between 1 and 32")
	case z.Same < 0.5 || z.Same > 1:
		return errors.New("same must be between 0.5 and 1")
	}
	return nil
}

// labeller gives texts labels.
type labeller interface {
	// Sizes are the numbers it works with.
	Sizes() labelSizes
	// Draft proposes labels for texts like these.
	Draft(ctx context.Context, w wanted, texts []string) ([]tag, error)
	// Sort gives each text a label. A text that it says nothing about is not in the answer.
	Sort(ctx context.Context, w wanted, labels []tag, texts []string) (map[int]choice, error)
	// Tidy puts labels together that say nearly the same, or that are kinds of one thing.
	Tidy(ctx context.Context, w wanted, labels []tag, documents []int) ([]bundle, error)
	// Fold gives each small label the number of the closest one that stays. One that is close to none is not in the
	// answer.
	Fold(ctx context.Context, w wanted, labels, small []tag) (map[int]int, error)
}

// labellers are the algorithms that do it. All of them ask a language model.
var labellers = algo.NewStage[llmgateway.Generator, labeller]("cluster_labels", byAModel)

// init registers the algorithm.
func init() {
	algo.Register(labellers, byAModel, "A language model gives every text a label from a list that grows as it reads. "+
		"Runs only when somebody starts it.", labelSizes{AtOnce: 15, Sample: 60, Chars: 1200, Candidates: 5, Shown: 80,
		Same: 0.85, Workers: 8},
		func(g llmgateway.Generator, z labelSizes) (labeller, error) { return modelLabeller{z, g}, nil })
}

// modelLabeller has a language model do it.
type modelLabeller struct {
	labelSizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelLabeller) Sizes() labelSizes { return m.labelSizes }

// asked is the wish as the model reads it.
func (w wanted) asked() string {
	if w.Criterion == "" {
		return "what each document is about"
	}
	return w.Criterion
}

// many is the wish for a number of groups as the model reads it.
func (w wanted) many() string {
	if w.Groups == 0 {
		return "as many as the documents need"
	}
	return "about " + strconv.Itoa(w.Groups)
}

// Draft makes one call.
func (m modelLabeller) Draft(ctx context.Context, w wanted, texts []string) ([]tag, error) {
	list, err := lines(shortened(texts, m.Chars))
	if err != nil {
		return nil, err
	}
	var out struct {
		Labels []tag `json:"labels"`
	}
	err = ask(ctx, m.gen, question{step: DraftStep, system: prompts.Text("clusters/draft_labels"),
		text:   prompts.Fill("clusters/draft_labels_message", "by", w.asked(), "many", w.many(), "documents", list),
		answer: map[string]any{"labels": listOf(map[string]any{"name": aText, "about": aText})}}, &out)
	return out.Labels, err
}

// numberedTag is a label with its number.
type numberedTag struct {
	Number    int `json:"number"`
	Documents int `json:"documents,omitempty"`
	tag
}

// Sort makes one call. The labels come before the documents, so that a provider can keep what stays the same.
func (m modelLabeller) Sort(ctx context.Context, w wanted, labels []tag, texts []string) (map[int]choice, error) {
	known := make([]numberedTag, len(labels))
	for i, l := range labels {
		known[i] = numberedTag{Number: i + 1, tag: l}
	}
	type doc struct {
		Number int    `json:"number"`
		Text   string `json:"text"`
	}
	docs := make([]doc, len(texts))
	for i, t := range texts {
		docs[i] = doc{i + 1, Short(t, m.Chars)}
	}
	one, err := lines(known)
	if err != nil {
		return nil, err
	}
	two, err := lines(docs)
	if err != nil {
		return nil, err
	}
	var out struct {
		Documents []struct {
			Number   int    `json:"number"`
			Label    int    `json:"label"`
			NewLabel string `json:"new_label"`
			About    string `json:"about"`
		} `json:"documents"`
	}
	err = ask(ctx, m.gen, question{step: LabelStep, system: prompts.Text("clusters/label_documents"),
		text: prompts.Fill("clusters/label_documents_message", "by", w.asked(), "many", w.many(), "labels", one,
			"documents", two),
		answer: map[string]any{"documents": listOf(map[string]any{"number": aNumber, "label": aNumber,
			"new_label": aText, "about": aText})}}, &out)
	if err != nil {
		return nil, err
	}
	good := map[int]choice{}
	for _, d := range out.Documents {
		if d.Number < 1 || d.Number > len(texts) || d.Label < 0 || d.Label > len(labels) {
			continue
		}
		v := choice{Label: d.Label}
		if d.Label == 0 {
			v.New = tag{d.NewLabel, d.About}.cut()
		}
		good[d.Number-1] = v
	}
	return good, nil
}

// Tidy makes one call.
func (m modelLabeller) Tidy(ctx context.Context, w wanted, labels []tag, documents []int) ([]bundle, error) {
	known := make([]numberedTag, len(labels))
	for i, l := range labels {
		known[i] = numberedTag{i + 1, documents[i], l}
	}
	list, err := lines(known)
	if err != nil {
		return nil, err
	}
	var out struct {
		Groups []bundle `json:"groups"`
	}
	err = ask(ctx, m.gen, question{step: DraftStep, system: prompts.Text("clusters/tidy_labels"),
		text: prompts.Fill("clusters/tidy_labels_message", "by", w.asked(), "many", w.many(), "labels", list),
		answer: map[string]any{"groups": listOf(map[string]any{"name": aText, "about": aText,
			"labels": numbers})}}, &out)
	return out.Groups, err
}

// Fold makes one call.
func (m modelLabeller) Fold(ctx context.Context, w wanted, labels, small []tag) (map[int]int, error) {
	var parts [2]string
	for n, list := range [][]tag{labels, small} {
		all := make([]numberedTag, len(list))
		for i, l := range list {
			all[i] = numberedTag{Number: i + 1, tag: l}
		}
		var err error
		if parts[n], err = lines(all); err != nil {
			return nil, err
		}
	}
	var out struct {
		Labels []struct {
			Number int `json:"number"`
			Under  int `json:"under"`
		} `json:"labels"`
	}
	err := ask(ctx, m.gen, question{step: DraftStep, system: prompts.Text("clusters/fold_labels"),
		text:   prompts.Fill("clusters/fold_labels_message", "by", w.asked(), "labels", parts[0], "small", parts[1]),
		answer: map[string]any{"labels": listOf(map[string]any{"number": aNumber, "under": aNumber})}}, &out)
	under := map[int]int{}
	for _, l := range out.Labels {
		if l.Number >= 1 && l.Number <= len(small) && l.Under >= 1 && l.Under <= len(labels) {
			under[l.Number-1] = l.Under
		}
	}
	return under, err
}

// cut brings a label to the size that is kept.
func (t tag) cut() tag {
	return tag{Short(strings.Join(strings.Fields(t.Name), " "), mostLabelName),
		Short(t.About, mostSummary)}
}

// key is a label as it is compared: without case and marks at its ends.
func (t tag) key() string { return strings.ToLower(strings.Trim(t.Name, " .,:;\"'“”")) }

// Labellings: what people start to have a language model label the documents. Nothing starts by itself, because it is a
// call for every few documents. Somebody sees the number of calls first and sets the most there may be. New documents
// wait until somebody has the labelling go on.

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
		if err := st.InsertMany(ctx, tags, tagRows(id, start)); err != nil {
			return err
		}
		return modelsOf{Picked: kset.Picked(ctx).GetSteps()}.save(ctx, st, id)
	})
	if err != nil {
		return nil, err
	}
	if err := s.fileLabels(ctx, sc, id, "start"); err != nil {
		return nil, err
	}
	return s.labelling(ctx, st, id)
}

// modelsOf is what is kept about the models of a labelling: those that somebody chose for it, by step, and the one that
// gave the last labels. It goes on for longer than the request that chose them.
type modelsOf struct {
	Picked map[string]*commonv1.ModelSpec `json:"picked"`
	Used   string                         `json:"used"`
}

// modelsKey is where they are kept.
func modelsKey(labelling string) string { return "clusters.labelling " + labelling }

// save keeps them.
func (m modelsOf) save(ctx context.Context, st *store.Store, labelling string) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var plain map[string]any
	if err := json.Unmarshal(raw, &plain); err != nil {
		return err
	}
	return st.KVSet(ctx, modelsKey(labelling), plain)
}

// readModels reads them.
func readModels(ctx context.Context, st *store.Store, labelling string) (modelsOf, error) {
	var out modelsOf
	v, err := st.KVGet(ctx, modelsKey(labelling), nil)
	if err != nil || v == nil {
		return out, err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

// noteModel writes down which model gave labels. Somebody may have chosen another one while it did.
func noteModel(ctx context.Context, st *store.Store, labelling, model string) error {
	if model == "" {
		return nil
	}
	now, err := readModels(ctx, st, labelling)
	if err != nil || now.Used == model {
		return err
	}
	now.Used = model
	return now.save(ctx, st, labelling)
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
		if picked := kset.Picked(ctx).GetSteps(); picked != nil {
			had, err := readModels(ctx, st, m.Id)
			if err == nil {
				err = modelsOf{Picked: picked, Used: had.Used}.save(ctx, st, m.Id)
			}
			if err != nil {
				return nil, err
			}
		}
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
		if err := st.KVSet(ctx, modelsKey(id), nil); err != nil {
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
	if err != nil {
		return nil, err
	}
	out := labellingOf(r, n)
	models, err := readModels(ctx, st, id)
	out.Model = models.Used
	return out, err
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

// The job that labels. It reads the texts a few at a time, and several calls run at once. The first call goes alone and
// each one that is answered makes room for one more, so that the frequent labels are there before many calls ask for
// them, and a model that is slow is not flooded. Every answer is kept at once, so a run that ends early has lost
// nothing. A labelling makes no more calls than somebody allowed.

// callsAtOnce are the calls of one job. The next job goes on.
const callsAtOnce = 200

// takeFor is how long a job takes in new documents before the next one goes on with that.
const takeFor = 30 * time.Second

var (
	errMostCalls = errors.New("it made as many calls as were allowed")
	errHalted    = errors.New("somebody stopped it")
	errForgotten = errors.New("somebody deleted it")
)

// pooled is a label with its vector, by which labels that are like a text or like each other are found.
type pooled struct {
	id string
	tag
	vec []float32
}

// labelRun is one job at work.
type labelRun struct {
	s   *Service
	st  *store.Store
	id  string
	job int64
	how labeller
	z   labelSizes
	e   docs.Embedder
	w   wanted

	mu    sync.Mutex // over what follows
	pool  []pooled
	calls int64
	most  int64
	texts int64
	seq   int64
	left  int64
	grown bool
}

// Label is the handler of clusters.label jobs.
func (s *Service) Label(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	var in labelJob
	if err := json.Unmarshal(j.Payload, &in); err != nil {
		return nil, err
	}
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	r, err := takeLabelling(ctx, st, in.ID)
	if err != nil || r == nil {
		return nil, err
	}
	x := &labelRun{s: s, st: st, id: in.ID, job: j.ID, calls: store.Int(r, "calls"), most: store.Int(r, "max_calls"),
		texts: store.Int(r, "texts"), seq: store.Int(r, "seq"), grown: store.Bool(r, "grown"),
		w: wanted{store.Str(r, "criterion"), int(store.Int(r, "many"))}}
	models, err := readModels(ctx, st, in.ID)
	if err != nil {
		return nil, err
	}
	ctx, used := llmgateway.Noting(kset.WithPicked(ctx, &commonv1.Models{Steps: models.Picked}))
	quiet := x.beat(ctx)
	more, err := x.run(ctx, r)
	quiet()
	if err := noteModel(context.WithoutCancel(ctx), st, in.ID, used()[LabelStep]); err != nil {
		slog.WarnContext(ctx, "the model of a labelling was not written down", "labelling", in.ID, "error", err)
	}
	return nil, x.finish(context.WithoutCancel(ctx), more, err)
}

// takeLabelling claims a labelling for a job, nil when it does not run or another job is at it.
func takeLabelling(ctx context.Context, st *store.Store, id string) (store.Row, error) {
	var out store.Row
	err := st.Exclusive(ctx, "clusters.label "+id, func(ctx context.Context) error {
		r, err := st.Get(ctx, labellings, id)
		if err != nil || r == nil || store.Str(r, "state") != running ||
			time.Since(bitemporal.Moment(store.Str(r, "at"))) < silent {
			return err
		}
		out = r
		_, err = st.Update(ctx, labellings, expr.Eq("id", id), "", store.Row{"at": store.Now()})
		return err
	})
	return out, err
}

// beat says every now and then that the labelling is worked on, also while a model takes its time, so that no other job
// takes it for lost. The result ends it.
func (x *labelRun) beat(ctx context.Context) func() {
	ctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(silent / 4)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_, err := x.st.Update(ctx, labellings, expr.Eq("id", x.id), "", store.Row{"at": store.Now()})
				if err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "a labelling could not say that it goes on", "labelling", x.id, "error", err)
				}
			}
		}
	})
	return func() {
		stop()
		wg.Wait()
	}
}

// finish writes how far the labelling is, and files the next job when there is more to do.
func (x *labelRun) finish(ctx context.Context, more bool, err error) error {
	set := store.Row{"at": nil, "calls": x.calls, "grown": x.grown}
	switch {
	case errors.Is(err, errHalted), errors.Is(err, errForgotten):
	case errors.Is(err, errMostCalls):
		set["state"] = stopped
		set["note"] = "It reached the limit of " + strconv.FormatInt(x.calls, 10) + " calls."
	case err != nil:
		slog.WarnContext(ctx, "documents could not be labelled", "labelling", x.id, "error", err)
		set["state"], set["note"] = stopped, Short(err.Error(), mostSummary)
	case !more:
		set["state"] = done
	}
	if _, err := x.st.Update(ctx, labellings, expr.Eq("id", x.id), "", set); err != nil {
		return err
	}
	if more && err == nil {
		return x.s.fileLabels(ctx, x.st.Scope(), x.id, "after "+strconv.FormatInt(x.job, 10))
	}
	return nil
}

// ready picks the algorithm and what labels are compared with, and reads the labels there are.
func (x *labelRun) ready(ctx context.Context) error {
	var err error
	if x.how, _, err = choose(ctx, x.s, labellers, LabelStep, true); err != nil {
		return err
	}
	x.z = x.how.Sizes()
	if x.e, _, err = x.s.model(ctx); err != nil {
		return err
	}
	if x.e == nil {
		x.e = docs.NewHashEmbedder(0)
	}
	return x.fill(ctx)
}

// run reads the next texts, and tells whether there are more.
func (x *labelRun) run(ctx context.Context, r store.Row) (bool, error) {
	if err := x.ready(ctx); err != nil {
		return false, err
	}
	if behind, err := x.s.take(ctx, x.st, time.Now().Add(takeFor)); err != nil || behind {
		return behind, err
	}
	known, err := stateOf(ctx, x.st)
	if err != nil || known == nil {
		return false, err
	}
	each := store.Bool(r, "each")
	texts, err := unlabelled(ctx, x.st, x.id, each)
	if err != nil {
		return false, err
	}
	x.left = int64(len(texts))
	if err := x.count(ctx, store.Row{"step": known.step, "left_over": x.left}); err != nil {
		return false, err
	}
	if !store.Bool(r, "drafted") && len(texts) > 0 {
		if err := x.draft(ctx, basic.Spread(texts, x.z.Sample), each); err != nil {
			return false, err
		}
	}
	now := texts[:min(len(texts), callsAtOnce*x.z.AtOnce)]
	if err := x.sortAll(ctx, now, each); err != nil || len(now) < len(texts) {
		return true, err
	}
	return false, x.tidy(ctx)
}

// fill reads the labels there are.
func (x *labelRun) fill(ctx context.Context) error {
	rows, err := x.st.Rows(ctx, tags, store.Query{Where: expr.And(expr.Eq("labelling", x.id), expr.Eq("made", false)),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil || len(rows) == 0 {
		return err
	}
	all := make([]tag, len(rows))
	for i, r := range rows {
		all[i] = tag{store.Str(r, "name"), store.Str(r, "about")}
	}
	vs, err := x.vectors(ctx, all)
	if err != nil {
		return err
	}
	for i, r := range rows {
		x.pool = append(x.pool, pooled{store.Str(r, "id"), all[i], vs[i]})
	}
	return nil
}

// vectors are what labels are compared by.
func (x *labelRun) vectors(ctx context.Context, all []tag) ([][]float32, error) {
	names := make([]string, len(all))
	for i, t := range all {
		names[i] = t.Name
	}
	return x.embed(ctx, names)
}

// embed gives texts vectors of length one, a few at a time.
func (x *labelRun) embed(ctx context.Context, texts []string) ([][]float32, error) {
	var out [][]float32
	for some := range slices.Chunk(texts, batch) {
		vs, err := x.e.Embed(ctx, some)
		if err != nil {
			return nil, err
		}
		if len(vs) != len(some) {
			return nil, errors.New("the embedding model did not answer for every text")
		}
		out = append(out, vs...)
	}
	return out, nil
}

// spend counts a call before it is made.
func (x *labelRun) spend() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.calls >= x.most {
		return errMostCalls
	}
	x.calls++
	return nil
}

// count writes the calls with some other values, and hears whether somebody stopped the labelling or allowed more.
func (x *labelRun) count(ctx context.Context, set store.Row) error {
	set["calls"], set["at"] = x.calls, store.Now()
	if _, err := x.st.Update(ctx, labellings, expr.Eq("id", x.id), "", set); err != nil {
		return err
	}
	r, err := x.st.Get(ctx, labellings, x.id)
	if err != nil {
		return err
	}
	if r == nil {
		return errForgotten
	}
	if store.Str(r, "state") != running {
		return errHalted
	}
	x.most = store.Int(r, "max_calls")
	return nil
}

// read is what the model reads of some texts: the first document of each.
func (x *labelRun) read(ctx context.Context, texts []string, each bool) ([]string, error) {
	doc := make([]string, len(texts))
	if each {
		copy(doc, texts)
	} else {
		rows, err := x.st.Rows(ctx, places, store.Query{Where: expr.In("wording", texts...),
			Cols: []string{"id", "wording"}, Order: []expr.Order{expr.Desc("id")}})
		if err != nil {
			return nil, err
		}
		first := make(map[string]string, len(texts))
		for _, r := range rows {
			first[store.Str(r, "wording")] = store.Str(r, "id")
		}
		for i, t := range texts {
			doc[i] = first[t]
		}
	}
	body, err := x.s.bodies(ctx, doc)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(texts))
	for i, id := range doc {
		out[i] = wordsFor(body[id])
	}
	return out, nil
}

// draft has the first labels proposed.
func (x *labelRun) draft(ctx context.Context, sample []string, each bool) error {
	if len(sample) > 0 {
		texts, err := x.read(ctx, sample, each)
		if err != nil {
			return err
		}
		if err := x.spend(); err != nil {
			return err
		}
		all, err := x.how.Draft(ctx, x.w, texts)
		if err != nil {
			return err
		}
		if _, err := x.add(ctx, all[:min(len(all), mostStart)]); err != nil {
			return err
		}
	}
	return x.count(ctx, store.Row{"drafted": true, "grown": x.grown})
}

// add puts labels into the pool, but for those that are there in other words, and gives the id of each.
func (x *labelRun) add(ctx context.Context, all []tag) ([]string, error) {
	out := make([]string, len(all))
	if len(all) == 0 {
		return out, nil
	}
	for i := range all {
		all[i] = all[i].cut()
	}
	vs, err := x.vectors(ctx, all)
	if err != nil {
		return nil, err
	}
	for i, t := range all {
		if t.key() == "" {
			continue
		}
		if out[i] = x.same(t, vs[i]); out[i] != "" {
			continue
		}
		row := tagRows(x.id, []tag{t})[0]
		if out[i], err = x.st.Insert(ctx, tags, row); err != nil {
			return nil, err
		}
		x.pool, x.grown = append(x.pool, pooled{out[i], t, vs[i]}), true
	}
	return out, nil
}

// same is the label of the pool that says the same, empty when there is none.
func (x *labelRun) same(t tag, v []float32) string {
	best, most := "", x.z.Same
	for _, p := range x.pool {
		if p.key() == t.key() {
			return p.id
		}
		if like := cosine(p.vec, v); like > most {
			best, most = p.id, like
		}
	}
	return best
}

// cosine is how alike two vectors of length one are.
func cosine(a, b []float32) float64 {
	sum := 0.0
	for i := range min(len(a), len(b)) {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// sortAll labels texts, with one more call at a time for each that was answered. The first error ends it once the
// calls that are out have been answered.
func (x *labelRun) sortAll(ctx context.Context, texts []string, each bool) error {
	answers := make(chan error)
	out, room := 0, 1
	var failed error
	for some := range slices.Chunk(texts, x.z.AtOnce) {
		for out >= room {
			failed = cmp.Or(failed, <-answers)
			out, room = out-1, min(room+1, x.z.Workers)
		}
		if failed != nil {
			break
		}
		out++
		go func() { answers <- x.sortSome(ctx, some, each) }()
	}
	for ; out > 0; out-- {
		failed = cmp.Or(failed, <-answers)
	}
	return failed
}

// sortSome labels a few texts. The model is asked once more about those that it left out, or about all when nothing can
// be read from its answer. What it leaves out again has no label.
func (x *labelRun) sortSome(ctx context.Context, keys []string, each bool) error {
	texts, err := x.read(ctx, keys, each)
	if err != nil {
		return err
	}
	for range 2 {
		known, err := x.near(ctx, texts)
		if err != nil {
			return err
		}
		if err := x.spend(); err != nil {
			return err
		}
		labels := make([]tag, len(known))
		for i, k := range known {
			labels[i] = k.tag
		}
		said, err := x.how.Sort(ctx, x.w, labels, texts)
		if err != nil && !errors.Is(err, errUnusable) {
			return err
		}
		if err := x.keep(ctx, keys, known, said); err != nil {
			return err
		}
		keys, texts = without(keys, said), without(texts, said)
		if len(keys) == 0 {
			return nil
		}
	}
	none := map[int]choice{}
	for i := range keys {
		none[i] = choice{}
	}
	return x.keep(ctx, keys, nil, none)
}

// without leaves out what the model said something about.
func without(all []string, said map[int]choice) []string {
	var out []string
	for i, s := range all {
		if _, ok := said[i]; !ok {
			out = append(out, s)
		}
	}
	return out
}

// near are the labels to show for some texts: all while there are few, else the most alike ones of each text.
func (x *labelRun) near(ctx context.Context, texts []string) ([]pooled, error) {
	x.mu.Lock()
	pool := slices.Clone(x.pool)
	x.mu.Unlock()
	if len(pool) <= x.z.Shown {
		return pool, nil
	}
	vs, err := x.embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	want := map[int]bool{}
	for _, v := range vs {
		order := make([]int, len(pool))
		like := make([]float64, len(pool))
		for i, p := range pool {
			order[i], like[i] = i, cosine(p.vec, v)
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(like[b], like[a]) })
		for _, i := range order[:min(len(order), x.z.Candidates)] {
			want[i] = true
		}
	}
	var out []pooled
	for i, p := range pool {
		if want[i] {
			out = append(out, p)
		}
	}
	return out, nil
}

// keep writes what the model said about some texts, one answer after the other. An answer that came after somebody
// stopped the labelling is kept too, because it was paid for.
func (x *labelRun) keep(ctx context.Context, keys []string, known []pooled, said map[int]choice) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	was, grown, halted := len(x.pool), x.grown, false
	err := x.st.InTx(ctx, func(ctx context.Context) error {
		at := slices.DeleteFunc(sortedInts(said), func(i int) bool { return i >= len(keys) })
		fresh := make([]tag, len(at))
		for k, i := range at {
			fresh[k] = said[i].New
		}
		made, err := x.add(ctx, fresh)
		if err != nil {
			return err
		}
		rows, ids := make([]store.Row, len(at)), make([]string, len(at))
		for k, i := range at {
			label := made[k]
			if n := said[i].Label; n > 0 {
				label = known[n-1].id
			}
			ids[k] = taggedID(x.id, keys[i])
			rows[k] = store.Row{"id": ids[k], "labelling": x.id, "text": keys[i], "label": label, "seq": x.seq + 1}
		}
		if len(rows) > 0 {
			if _, err := x.st.Delete(ctx, tagged, expr.In("id", ids...)); err != nil {
				return err
			}
			if err := x.st.InsertMany(ctx, tagged, rows); err != nil {
				return err
			}
		}
		n := int64(len(rows))
		err = x.count(ctx, store.Row{"seq": x.seq + 1, "texts": x.texts + n, "left_over": max(0, x.left-n),
			"grown": x.grown})
		if halted = errors.Is(err, errHalted); err != nil && !halted {
			return err
		}
		x.seq, x.texts, x.left = x.seq+1, x.texts+n, max(0, x.left-n)
		counted(stepLabel, len(rows))
		return nil
	})
	if err != nil {
		x.pool, x.grown = x.pool[:was], grown
		return err
	}
	if halted {
		return errHalted
	}
	return nil
}

// Labels: groups that documents are in already, such as the values of a field or the subjects of a taxonomy. A corpus
// reads the label of each document once and hears of changes from the source after that. That takes a while for a
// million documents the first time, so a look reads for a moment and says how far it is.

// Labels is a source of such groups. It works on the scope of the context.
type Labels interface {
	// By names the source.
	By() pb.By
	// Choices are what the documents can be grouped by, the best first: the fields, or the taxonomies.
	Choices(ctx context.Context) ([]*pb.Choice, error)
	// Tree reads the groups of a choice. It is a refusal when there is no such choice.
	Tree(ctx context.Context, of string) (*Tree, error)
	// Changed reads documents whose label may have changed after a cursor, empty for the beginning, and returns the
	// cursor to go on from. It is at the end when more is false. A document that comes again has its new label.
	Changed(ctx context.Context, of, after string, limit int) (some []Labelled, next string, more bool, err error)
}

// Tree is the groups of a choice. Without groups every label is a group with itself as its name.
type Tree struct {
	Name    string
	Version string // another one when the groups change
	Groups  []Label
}

// Label is a group that documents can be in.
type Label struct {
	ID, Parent string // Parent is empty at the top
	Name       string
	About      string
}

// Labelled is a document with its label, empty when it has none. A document counts once, so it has one label.
type Labelled struct {
	Doc, Label string
}

const (
	// deepest is how many levels of a tree are looked at. It also ends a circle of parents.
	deepest = 20
	// mostLabelled is how many choices of a corpus are kept, with a label for every document.
	mostLabelled = 6
)

// labelled is what a corpus knows of one choice.
type labelled struct {
	from   Labels
	of     string
	cursor string
	done   bool             // everything there was has been read
	change int              // goes up whenever a label changes
	names  []string         // the labels
	number map[string]int32 // of a label
	in     map[string]int32 // the label of each document
	tree   *Tree
	above  map[string]Label
	used   time.Time
}

// labelsBy is the source of labels of a kind, nil when there is none.
func (s *Service) labelsBy(by pb.By) Labels {
	for _, l := range s.Labels {
		if l.By() == by {
			return l
		}
	}
	return nil
}

// labelsKey is what a corpus keeps a choice under.
func labelsKey(by pb.By, of string) string { return fmt.Sprintf("%d %s", by, of) }

// labels brings what the corpus knows of a choice up to date, as far as a moment allows.
func (x *sight) labels(ctx context.Context, by pb.By, of string) (*labelled, error) {
	key := labelsKey(by, of)
	l := x.c.labels[key]
	if l != nil && x.read[key] {
		return l, nil
	}
	if l == nil {
		from := x.s.labelsBy(by)
		if from == nil {
			return nil, fault.Invalid("documents cannot be grouped by that here")
		}
		l = &labelled{from: from, of: of, number: map[string]int32{}, in: map[string]int32{}}
	}
	var err error
	if l.tree, err = l.from.Tree(ctx, of); err != nil {
		return nil, err
	}
	l.above = make(map[string]Label, len(l.tree.Groups))
	for _, g := range l.tree.Groups {
		l.above[g.ID] = g
	}
	if err := l.read(ctx, time.Now().Add(glance)); err != nil {
		return nil, err
	}
	l.used = time.Now()
	x.c.keepLabels(key, l, mostHeld)
	x.read[key] = true
	return l, nil
}

// keepLabels keeps a choice, and forgets those that nobody looked at for the longest time while there are too many or
// with them the corpus takes more room than most.
func (c *corpus) keepLabels(key string, l *labelled, most int) {
	c.labels[key] = l
	for len(c.labels) > mostLabelled || len(c.labels) > 1 && c.size() > most {
		oldest := key
		for k, o := range c.labels {
			if o.used.Before(c.labels[oldest].used) {
				oldest = k
			}
		}
		delete(c.labels, oldest)
	}
}

// size is how much room a corpus takes, in documents. The label of a document takes about half of what it does.
func (c *corpus) size() int {
	n := len(c.docs)
	for _, l := range c.labels {
		n += len(l.in) / 2
	}
	return n
}

// read goes on reading labels until all are read or the time is over.
func (l *labelled) read(ctx context.Context, until time.Time) (err error) {
	ctx, done := telemetry.Work(ctx, "clusters", "labels")
	defer func() { done(err) }()
	for l.done = false; !l.done; {
		some, next, more, err := l.from.Changed(ctx, l.of, l.cursor, stepSize)
		if err != nil {
			return err
		}
		for _, d := range some {
			l.put(d)
		}
		l.cursor, l.done = next, !more
		if time.Now().After(until) {
			return nil
		}
	}
	return nil
}

// put notes the label of a document.
func (l *labelled) put(d Labelled) {
	n, ok := l.number[d.Label]
	if !ok {
		n = int32(min(len(l.names), math.MaxInt32)) //nolint:gosec // it is cut to fit
		l.number[d.Label], l.names = n, append(l.names, d.Label)
	}
	if was, known := l.in[d.Doc]; !known || was != n {
		l.in[d.Doc] = n
		l.change++
	}
}

// labelOf is the number of a document's label, -1 for a document without one. ok is false while that is not known.
func (l *labelled) labelOf(doc string) (int32, bool) {
	if n, ok := l.in[doc]; ok {
		return n, true
	}
	return -1, l.done
}

// path is a label with those above it, the top one first. A label that the tree does not have is none, and has no
// path. Without a tree it is the label itself.
func (l *labelled) path(label string) []string {
	if label == "" {
		return nil
	}
	if len(l.tree.Groups) == 0 && l.tree.Version == "" {
		return []string{label}
	}
	var out []string
	for g, ok := l.above[label]; ok && len(out) < deepest; g, ok = l.above[g.Parent] {
		out = append([]string{g.ID}, out...)
	}
	return out
}

// group is a label as a group, by its id.
func (l *labelled) group(label string) Label {
	if g, ok := l.above[label]; ok {
		return g
	}
	return Label{ID: label, Name: label}
}

// levels is how deep the tree is below a label, or in all when that is empty.
func (l *labelled) levels(below string) int {
	most, from := 0, len(l.path(below))
	for _, g := range l.tree.Groups {
		p := l.path(g.ID)
		if from == 0 || len(p) > from && p[from-1] == below {
			most = max(most, len(p)-from)
		}
	}
	return most
}

// version says what groups made of these labels hang on.
func (l *labelled) version() string {
	return fmt.Sprintf("%s %s %d %t", l.of, l.tree.Version, l.change, l.done)
}

// The end of a labelling: labels that say nearly the same are put under one. The narrow ones stay below it, so a person
// can look at either level, and nothing that a document was labelled with is lost.

// tidy has the labels put together, when there are new ones since the last time.
func (x *labelRun) tidy(ctx context.Context) error {
	if !x.grown || len(x.pool) < 2 {
		return nil
	}
	shown, documents, err := x.largest(ctx)
	if err != nil {
		return err
	}
	labels := make([]tag, len(shown))
	for i, p := range shown {
		labels[i] = p.tag
	}
	all, err := x.together(ctx, labels, documents)
	if err != nil {
		return err
	}
	if all, err = x.fold(ctx, all, shown, documents); err != nil {
		return err
	}
	return x.st.InTx(ctx, func(ctx context.Context) error {
		if err := x.regroup(ctx, shown, all); err != nil {
			return err
		}
		x.grown, x.seq = false, x.seq+1
		return x.count(ctx, store.Row{"grown": false, "seq": x.seq})
	})
}

// together asks which labels say the same, and once more when nothing can be read from the answer. After that the
// labels stay as they are, since every document has one already.
func (x *labelRun) together(ctx context.Context, labels []tag, documents []int) ([]bundle, error) {
	for range 2 {
		if err := x.spend(); err != nil {
			return nil, err
		}
		all, err := x.how.Tidy(ctx, x.w, labels, documents)
		if !errors.Is(err, errUnusable) {
			return all, err
		}
	}
	return nil, nil
}

// foldAt is how many labels one call puts under broader ones.
const foldAt = 40

// fold brings the labels closer to the number that a person wants. Where a model leaves many more, the largest stay
// and each of the others is put under the closest of them. One that has nothing to do with any stays.
func (x *labelRun) fold(ctx context.Context, all []bundle, shown []pooled, documents []int) ([]bundle, error) {
	tops := topsOf(all, shown)
	if x.w.Groups == 0 || len(tops) <= x.w.Groups+x.w.Groups/4 {
		return all, nil
	}
	size := func(b bundle) int {
		n := 0
		for _, l := range b.Labels {
			n += documents[l-1]
		}
		return n
	}
	slices.SortStableFunc(tops, func(a, b bundle) int { return cmp.Compare(size(b), size(a)) })
	kept, rest := tops[:x.w.Groups], tops[x.w.Groups:]
	kept = slices.Clip(kept)
	var alone []bundle
	labels := make([]tag, len(kept))
	for i, b := range kept {
		labels[i] = b.tag
	}
	for some := range slices.Chunk(rest, foldAt) {
		small := make([]tag, len(some))
		for i, b := range some {
			small[i] = b.tag
		}
		if err := x.spend(); err != nil {
			return nil, err
		}
		found, err := x.how.Fold(ctx, x.w, labels, small)
		if err != nil && !errors.Is(err, errUnusable) {
			return nil, err
		}
		for i, b := range some {
			if to := found[i]; to > 0 {
				kept[to-1].Labels = append(kept[to-1].Labels, b.Labels...)
			} else {
				alone = append(alone, b)
			}
		}
	}
	return append(kept, alone...), nil
}

// topsOf are the labels that nothing is above: the bundles of a model, and every label in none of them.
func topsOf(all []bundle, shown []pooled) []bundle {
	taken := make([]bool, len(shown))
	var out []bundle
	for _, b := range all {
		b.tag = b.cut()
		var in []int
		for _, n := range b.Labels {
			if n >= 1 && n <= len(shown) && !taken[n-1] {
				taken[n-1], in = true, append(in, n)
			}
		}
		if len(in) > 0 {
			out = append(out, bundle{tag: b.tag, Labels: in})
		}
	}
	for i, p := range shown {
		if !taken[i] {
			out = append(out, bundle{tag: p.tag, Labels: []int{i + 1}})
		}
	}
	return out
}

// largest are the labels with the most texts, with the number of each. The model is shown no more than fit into a call.
func (x *labelRun) largest(ctx context.Context) ([]pooled, []int, error) {
	groups, err := x.st.GroupBy(ctx, tagged, expr.Eq("labelling", x.id), "label")
	if err != nil {
		return nil, nil, err
	}
	n := map[string]int{}
	for _, g := range groups {
		if id, ok := g.Keys[0].(string); ok {
			n[id] = int(g.N)
		}
	}
	out := slices.Clone(x.pool)
	slices.SortStableFunc(out, func(a, b pooled) int { return cmp.Compare(n[b.id], n[a.id]) })
	out = out[:min(len(out), mostTidied)]
	documents := make([]int, len(out))
	for i, p := range out {
		documents[i] = n[p.id]
	}
	return out, documents, nil
}

// regroup puts labels under others. What was put together before is forgotten, but a label that stood for others keeps
// its id when it is asked for by the same name, so that links to it still work.
func (x *labelRun) regroup(ctx context.Context, shown []pooled, all []bundle) error {
	mine := expr.Eq("labelling", x.id)
	old, err := x.st.Rows(ctx, tags, store.Query{Where: expr.And(mine, expr.Eq("made", true))})
	if err != nil {
		return err
	}
	made := map[string]string{}
	for _, r := range old {
		made[tag{Name: store.Str(r, "name")}.key()] = store.Str(r, "id")
	}
	if _, err := x.st.Update(ctx, tags, mine, "", store.Row{"parent": ""}); err != nil {
		return err
	}
	if _, err := x.st.Delete(ctx, tags, expr.And(mine, expr.Eq("made", true))); err != nil {
		return err
	}
	taken := make([]bool, len(shown))
	for _, b := range all {
		b.tag = b.cut()
		in := labelsIn(b, shown, taken)
		if len(in) < 2 || b.key() == "" {
			continue
		}
		if err := x.under(ctx, b.tag, in, made); err != nil {
			return err
		}
	}
	return nil
}

// under puts labels under one: the one among them that has the name, else a new one that stands for all of them.
func (x *labelRun) under(ctx context.Context, t tag, in []pooled, made map[string]string) error {
	top := ""
	for _, p := range in {
		if p.key() == t.key() {
			top = p.id
		}
	}
	if top == "" {
		r := tagRows(x.id, []tag{t})[0]
		r["made"] = true
		if id := made[t.key()]; id != "" {
			r["id"] = id
			delete(made, t.key())
		}
		var err error
		if top, err = x.st.Insert(ctx, tags, r); err != nil {
			return err
		}
	}
	var ids []string
	for _, p := range in {
		if p.id != top {
			ids = append(ids, p.id)
		}
	}
	_, err := x.st.Update(ctx, tags, expr.In("id", ids...), "", store.Row{"parent": top})
	return err
}

// labelsIn are the labels of a bundle that are in no other one.
func labelsIn(b bundle, shown []pooled, taken []bool) []pooled {
	var out []pooled
	for _, n := range b.Labels {
		if n < 1 || n > len(shown) || taken[n-1] {
			continue
		}
		taken[n-1], out = true, append(out, shown[n-1])
	}
	return out
}

// Keeping the names that a language model gives topics. They are found again by the centre of the topic, so a topic
// that takes in more documents keeps its name, and nothing is asked twice. The model is asked in a job, after somebody
// looked at topics that have no name yet, and until then the telling words stand in.

const (
	// NameKind is the kind of the jobs that have a language model name topics.
	NameKind = "clusters.name"

	marked    = 512  // the largest values of a centre, which it is known by
	sameTopic = 0.9  // how alike the centres of a topic are that keeps its name
	mostNames = 1000 // kept of a namespace, the newest
	namesID   = "names"
)

// mark is a centre as a sparse vector of its largest values, of length one.
type mark struct {
	at  []int32
	val []float32
}

// markOf makes the mark of a centre.
func markOf(centre []float32) mark {
	at := make([]int32, 0, len(centre))
	for i, v := range centre {
		if v != 0 {
			at = append(at, int32(i)) //nolint:gosec // a centre has some thousand places
		}
	}
	slices.SortFunc(at, func(a, b int32) int {
		return cmp.Or(cmp.Compare(math.Abs(float64(centre[b])), math.Abs(float64(centre[a]))), cmp.Compare(a, b))
	})
	m := mark{at: at[:min(len(at), marked)]}
	sum := 0.0
	for _, i := range m.at {
		sum += float64(centre[i]) * float64(centre[i])
	}
	for _, i := range m.at {
		m.val = append(m.val, centre[i]/float32(math.Sqrt(sum)))
	}
	return m
}

// spread is a mark as a vector with all its places.
func (m mark) spread(dims int) []float32 {
	out := make([]float32, dims)
	for k, i := range m.at {
		out[i] = m.val[k]
	}
	return out
}

// alike is the cosine of a mark and a vector of length one.
func (m mark) alike(v []float32) float64 {
	sum := 0.0
	for k, i := range m.at {
		if int(i) < len(v) {
			sum += float64(m.val[k]) * float64(v[i])
		}
	}
	return sum
}

// text writes a mark as text.
func (m mark) text() string {
	var raw []byte
	for k, i := range m.at {
		raw = binary.LittleEndian.AppendUint32(raw, uint32(i)) //nolint:gosec // it is a place, never negative
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(m.val[k]))
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// readMark reads it back. One that is not readable is like no centre.
func readMark(s string) mark {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw)%8 != 0 {
		return mark{}
	}
	var m mark
	for ; len(raw) > 0; raw = raw[8:] {
		m.at = append(m.at, int32(binary.LittleEndian.Uint32(raw)&math.MaxInt32)) //nolint:gosec // it fits now
		m.val = append(m.val, math.Float32frombits(binary.LittleEndian.Uint32(raw[4:])))
	}
	return m
}

// given is what is kept about the topics of a view, a row for each topic, nil where there is none.
type given struct {
	rows  []store.Row
	marks []mark
}

// source is what the centres of a view can be compared with: those of the same kind of vectors.
func (x *sight) source() string {
	if x.g.from == pb.By_BY_MEANING {
		return "meaning " + x.model
	}
	return "words"
}

// given finds the kept names of the topics, the pairs that are the most alike first. A name goes to one topic only.
func (x *sight) given(ctx context.Context) (*given, error) {
	rows, err := x.st.Rows(ctx, names, store.Query{Where: expr.Eq("view", x.source()),
		Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")}, Limit: mostNames})
	if err != nil {
		return nil, err
	}
	k := &given{rows: make([]store.Row, len(x.g.topics)), marks: make([]mark, len(x.g.topics))}
	centres := make([][]float32, len(x.g.topics))
	type pair struct {
		topic, row int
		like       float64
	}
	var pairs []pair
	for t, d := range x.g.topics {
		k.marks[t] = markOf(d.Centre)
		centres[t] = k.marks[t].spread(len(d.Centre))
	}
	for i, r := range rows {
		m := readMark(store.Str(r, "centre"))
		for t := range centres {
			if like := m.alike(centres[t]); like >= sameTopic {
				pairs = append(pairs, pair{t, i, like})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(b.like, a.like) })
	taken := map[int]bool{}
	for _, p := range pairs {
		if k.rows[p.topic] == nil && !taken[p.row] {
			k.rows[p.topic], taken[p.row] = rows[p.row], true
		}
	}
	return k, nil
}

// unnamed are the topics without a row, counted from 0.
func (k *given) unnamed() []int {
	var out []int
	for t, r := range k.rows {
		if r == nil {
			out = append(out, t)
		}
	}
	return out
}

// give writes the kept names into the topics of an answer. Two topics are about the same subject when the model said it
// of either.
func (k *given) give(to []*pb.Topic) {
	at := map[string]*pb.Topic{}
	for t, r := range k.rows {
		if r != nil {
			at[store.Str(r, "id")] = to[t]
		}
	}
	for t, r := range k.rows {
		to[t].Name, to[t].Summary = store.Str(r, "name"), store.Str(r, "summary")
		if other := at[store.Str(r, "same_as")]; other != nil && other != to[t] {
			to[t].SameAsId = other.Id
		}
	}
	for _, t := range to {
		for _, o := range to {
			if o.SameAsId == t.Id && t.SameAsId == "" {
				t.SameAsId = o.Id
			}
		}
	}
}

// names reads the names of the topics when a model gives them here, and has it name those that have none. It is nil
// when names are off. Topics that are about to change are not worth a call.
func (x *sight) names(ctx context.Context) (*given, *pb.Reading, error) {
	if x.g.piles != nil {
		return nil, nil, nil
	}
	n, err := x.s.namer(ctx)
	if err != nil {
		return nil, nil, err
	}
	if at, _ := n.Asks(); at == 0 || len(x.g.topics) == 0 {
		return nil, nil, nil
	}
	k, err := x.given(ctx)
	if err != nil {
		return nil, nil, err
	}
	left := len(k.unnamed())
	if left == 0 || x.current > 0 || !enough(x.reading) {
		return k, nil, nil
	}
	out := &pb.Reading{Done: basic.Int32(len(k.rows) - left), Total: basic.Int32(len(k.rows))}
	note, at, err := heard(ctx, x.st, namesID)
	if err != nil {
		return nil, nil, err
	}
	if note != "" && time.Since(at) < pause {
		out.Note = note
		return k, out, nil
	}
	return k, out, x.fileNaming(ctx)
}

// fileNaming files a job that names the topics of this view, at most one every ten seconds. Nothing is named for
// somebody who may not ask a model.
func (x *sight) fileNaming(ctx context.Context) error {
	if !mayAsk(ctx) {
		return nil
	}
	v, err := protojson.Marshal(x.g.message())
	if err != nil {
		return err
	}
	key := x.g.by.String() + x.g.inside.label + " " + strconv.Itoa(len(x.g.topics)) + " " +
		strconv.FormatInt(time.Now().Unix()/10, 10)
	return jobs.Once(ctx, x.s.Jobs, x.st.Scope(), jobs.Job{Kind: NameKind, DedupeKey: key, Payload: v})
}

// message is the view as it was used.
func (g *grouped) message() *pb.View {
	v := &pb.View{Topics: basic.Int32(len(g.topics)), By: g.by, Distance: g.distance, MinSize: basic.Int32(g.minSize),
		Of:    g.of,
		Level: basic.Int32(g.level)}
	if g.inside.on {
		v.Inside = &pb.Inside{By: g.inside.by, Of: g.inside.of, Label: g.inside.label}
	}
	return v
}

// Name is the handler of clusters.name jobs. It names the topics of one view that have no name yet.
func (s *Service) Name(ctx context.Context, j jobs.Job) (json.RawMessage, error) {
	ctx, st, err := s.Home.In(ctx, j.Scope)
	if err != nil {
		return nil, err
	}
	if err := kset.Known(ctx); err != nil {
		return nil, err
	}
	v := &pb.View{}
	if err := protojson.Unmarshal(j.Payload, v); err != nil {
		return nil, err
	}
	n, err := s.namer(ctx)
	if err != nil {
		return nil, err
	}
	if at, _ := n.Asks(); at == 0 {
		return nil, nil
	}
	if mine, err := claim(ctx, st, namesID); err != nil || !mine {
		return nil, err
	}
	w := &naming{s: s, st: st, n: n}
	err = s.see(ctx, j.Scope, v, w.collect)
	if err == nil {
		err = w.ask(ctx)
	}
	if err != nil {
		slog.WarnContext(ctx, "topics could not be named", "error", err)
		return nil, say(context.WithoutCancel(ctx), st, namesID, "The language model gave no names: "+
			Short(err.Error(), 200))
	}
	return nil, st.KVSet(ctx, readingKey+namesID, nil)
}

// naming is one run that names topics.
type naming struct {
	s      *Service
	st     *store.Store
	n      namer
	source string
	known  *given
	all    []told // the topics that have no name come first
	docs   [][]string
	order  []int // of the topics in all
	ids    []string
}

// collect gathers what the model is told: the words of all topics, and examples of those without a name.
func (w *naming) collect(ctx context.Context, x *sight) error {
	if x.g.piles != nil {
		return nil
	}
	k, err := x.given(ctx)
	if err != nil {
		return err
	}
	w.source, w.known, w.order = x.source(), k, k.unnamed()
	_, examples := w.n.Asks()
	var ask []string
	for _, t := range w.order {
		ds := x.examples(t, examples)
		w.docs, ask = append(w.docs, ds), append(ask, ds...)
	}
	for t, r := range k.rows {
		if r != nil {
			w.order = append(w.order, t)
		}
	}
	body, err := x.s.bodies(ctx, ask)
	if err != nil {
		return err
	}
	for i, t := range w.order {
		about := told{Words: x.g.words[t]}
		if i < len(w.docs) {
			for _, d := range w.docs[i] {
				about.Examples = append(about.Examples, body[d].Title+"\n"+body[d].Body)
			}
		}
		w.all = append(w.all, about)
		w.ids = append(w.ids, store.Str(k.rows[t], "id"))
	}
	return nil
}

// examples are documents that show what a topic is about: its central one, and those of its largest patterns.
func (x *sight) examples(t, n int) []string {
	out := []string{x.c.central(x.c.base[x.g.topics[t].Central])}
	for i, p := range x.g.patterns {
		if len(out) == n {
			break
		}
		if id := x.c.central(p); x.g.topicOf[i] == t && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// ask goes through the topics without a name and keeps every answer at once, so that nothing is paid for twice.
func (w *naming) ask(ctx context.Context) error {
	atOnce, _ := w.n.Asks()
	for from := 1; from <= len(w.docs); from += atOnce {
		to := min(from+atOnce-1, len(w.docs))
		got, err := w.n.Name(ctx, w.all, from, to)
		if err != nil {
			return err
		}
		if err := w.keep(ctx, got, from, to); err != nil {
			return err
		}
		if err := w.s.lost(ctx, slices.Concat(w.docs[from-1:to]...), func(gone []string) error {
			return unname(ctx, w.st, gone)
		}); err != nil {
			return err
		}
	}
	return w.forget(ctx)
}

// keep writes what the model said. A topic it said nothing about keeps its words, and is not asked about again.
func (w *naming) keep(ctx context.Context, got map[int]said, from, to int) error {
	return w.st.InTx(ctx, func(ctx context.Context) error {
		for i := from; i <= to; i++ {
			x := got[i]
			same := ""
			if x.SameAs > 0 {
				same = w.ids[x.SameAs-1]
			}
			id, err := w.st.Insert(ctx, names, store.Row{"view": w.source, "name": x.Name, "summary": x.Summary,
				"centre": w.known.marks[w.order[i-1]].text(), "same_as": same,
				"docs": strings.Join(w.docs[i-1], " ")})
			if err != nil {
				return err
			}
			w.ids[i-1] = id
		}
		return say(ctx, w.st, namesID, "")
	})
}

// forget drops the oldest names beyond the limit.
func (w *naming) forget(ctx context.Context) error {
	rows, err := w.st.Rows(ctx, names, store.Query{Order: []expr.Order{expr.Desc("created_at"), expr.Asc("id")},
		Cols: []string{"id"}})
	if err != nil || len(rows) <= mostNames {
		return err
	}
	var old []string
	for _, r := range rows[mostNames:] {
		old = append(old, store.Str(r, "id"))
	}
	_, err = w.st.Delete(ctx, names, expr.In("id", old...))
	return err
}

// lost hands on those of some documents that were deleted while a model read them. What came of them was written after
// the deletion was settled, so nobody else takes it back.
func (s *Service) lost(ctx context.Context, docs []string, undo func(gone []string) error) error {
	for some := range slices.Chunk(docs, pageSize) {
		have, err := s.Docs.Documents(ctx, some)
		if err != nil {
			return err
		}
		gone := slices.DeleteFunc(slices.Clone(some), func(id string) bool { _, ok := have[id]; return ok })
		if len(gone) == 0 {
			continue
		}
		if err := undo(gone); err != nil {
			return err
		}
	}
	return nil
}

// unname drops the names that were made from documents that are gone.
func unname(ctx context.Context, st *store.Store, docs []string) error {
	rows, err := st.Rows(ctx, names, store.Query{Cols: []string{"id", "docs"}})
	if err != nil || len(rows) == 0 {
		return err
	}
	gone := map[string]bool{}
	for _, d := range docs {
		gone[d] = true
	}
	var old []string
	for _, r := range rows {
		if slices.ContainsFunc(strings.Fields(store.Str(r, "docs")), func(d string) bool { return gone[d] }) {
			old = append(old, store.Str(r, "id"))
		}
	}
	_, err = st.Delete(ctx, names, expr.In("id", old...))
	return err
}

// The names of topics. The telling words of a topic are its name, which needs no model. As an extra that somebody
// turns on, a language model reads the telling words and a few short examples, and gives every topic a name and a
// sentence. It also says which topics are about the same subject. It never moves a document: the groups are the same
// with it.

const (
	// NameStep is the step of the LLM Gateway that names topics.
	NameStep = "name_topics"

	mostTitle   = 80 // characters of a name that a model gives
	mostSummary = 300
)

// told is what a namer is told about a topic: its words, and the beginnings of a few documents.
type told struct {
	Words    []string
	Examples []string
}

// said is what a namer says about a topic.
type said struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	SameAs  int    `json:"same_as"` // the number of an earlier topic about the same subject, 0 for none
}

// namer gives topics names.
type namer interface {
	// Asks tells how many topics it names at once and how many examples of each it wants. It names none with 0.
	Asks() (topics, examples int)
	// Name says something about the topics from one number up to another. Topics are counted from 1. The others are
	// there to compare with.
	Name(ctx context.Context, all []told, from, to int) (map[int]said, error)
}

// namers are the algorithms that name topics.
var namers = algo.NewStage[llmgateway.Generator, namer]("cluster_names", "words")

// byWords leaves the telling words as the names.
type byWords struct{}

// Asks is nothing.
func (byWords) Asks() (topics, examples int) { return 0, 0 }

// Name is never needed.
func (byWords) Name(context.Context, []told, int, int) (map[int]said, error) { return nil, nil }

// byModel has a language model name topics.
type byModel struct {
	AtOnce   int `json:"at_once"`
	Examples int `json:"examples"`
	Chars    int `json:"chars"` // of an example
	gen      llmgateway.Generator
}

// Check refuses calls that are too small to compare topics or too large to pay for.
func (m byModel) Check() error {
	if m.AtOnce < 1 || m.AtOnce > mostTopics {
		return fmt.Errorf("at_once must be between 1 and %d", mostTopics)
	}
	if m.Examples < 1 || m.Examples > 10 {
		return errors.New("examples must be between 1 and 10")
	}
	if m.Chars < 50 || m.Chars > 4000 {
		return errors.New("chars must be between 50 and 4000")
	}
	return nil
}

// init registers the algorithms.
func init() {
	algo.Register(namers, "words", "Calls a topic by the words that tell it from the others. Needs no model.",
		struct{}{}, func(llmgateway.Generator, struct{}) (namer, error) { return byWords{}, nil })
	algo.Register(namers, "model", "A language model gives topics a name and a sentence, and says which are about the "+
		"same subject. It moves no document.", byModel{AtOnce: 20, Examples: 3, Chars: 300},
		func(g llmgateway.Generator, m byModel) (namer, error) {
			m.gen = g
			return m, nil
		})
}

// canName tells whether a language model could name topics here.
func (s *Service) canName(ctx context.Context) bool { return s.canAsk(ctx, NameStep) }

// namer is the algorithm the settings choose. Without a language model it is the one that needs none.
func (s *Service) namer(ctx context.Context) (namer, error) {
	n, _, err := choose(ctx, s, namers, NameStep, false)
	return n, err
}

// Asks are the topics of one call and the examples of each.
func (m byModel) Asks() (topics, examples int) { return m.AtOnce, m.Examples }

// Name makes one call.
func (m byModel) Name(ctx context.Context, all []told, from, to int) (map[int]said, error) {
	list, about := make([]string, len(all)), make([]string, 0, to-from+1)
	for i, t := range all {
		list[i] = fmt.Sprintf("%d. %s", i+1, topicName(t.Words))
		if i+1 < from || i+1 > to {
			continue
		}
		b, err := json.Marshal(map[string]any{"number": i + 1, "words": t.Words, "examples": m.cut(t.Examples)})
		if err != nil {
			return nil, err
		}
		about = append(about, string(b))
	}
	var out struct {
		Topics []numbered `json:"topics"`
	}
	err := ask(ctx, m.gen, question{step: NameStep, text: prompts.Fill("clusters/name_topics_message", "all",
		strings.Join(list, "\n"), "topics", strings.Join(about, "\n")), system: prompts.Text("clusters/name_topics"),
		answer: map[string]any{"topics": listOf(map[string]any{"number": aNumber, "name": aText, "summary": aText,
			"same_as": aNumber})}}, &out)
	if err != nil {
		return nil, err
	}
	return readSaid(out.Topics, from, to, len(all))
}

// cut shortens examples to what the model is shown.
func (m byModel) cut(texts []string) []string { return shortened(texts, m.Chars) }

// numbered is what a model says about the topic with a number.
type numbered struct {
	Number int `json:"number"`
	said
}

// readSaid reads the answer of a model. What it says about topics it was not asked about is passed over.
func readSaid(list []numbered, from, to, all int) (map[int]said, error) {
	good := map[int]said{}
	for _, x := range list {
		x.Name = Short(x.Name, mostTitle)
		x.Summary = Short(x.Summary, mostSummary)
		if x.Number < from || x.Number > to || x.Name == "" {
			continue
		}
		if x.SameAs < 1 || x.SameAs > all || x.SameAs == x.Number {
			x.SameAs = 0
		}
		good[x.Number] = x.said
	}
	if len(good) == 0 {
		return nil, errors.New("the model gave no names")
	}
	return good, nil
}

// The labels that a language model gave documents as groups. A label that was put under another one when they were
// tidied is the level below it. What was not read yet is a group of its own, so that the numbers add up while a model
// is reading.

const (
	waiting    = "waiting" // the group of the documents that were not read yet
	seqsAtOnce = 20        // writes of a labelling that are read at once
)

var newestFirst = []expr.Order{expr.Desc("created_at"), expr.Asc("id")}

// ByLabel groups documents by the labels of a labelling.
type ByLabel struct{ Of *Service }

// By is the label.
func (ByLabel) By() pb.By { return pb.By_BY_LABEL }

// titled is what a labelling is called.
func titled(r store.Row) string {
	if c := store.Str(r, "criterion"); c != "" {
		return c
	}
	return "What they are about"
}

// Choices are the labellings, the newest first.
func (b ByLabel) Choices(ctx context.Context) ([]*pb.Choice, error) {
	ctx, st, err := b.Of.Home.In(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	rows, err := st.Rows(ctx, labellings, store.Query{Order: newestFirst})
	if err != nil {
		return nil, err
	}
	out := make([]*pb.Choice, len(rows))
	for i, r := range rows {
		t, err := treeOf(ctx, st, r)
		if err != nil {
			return nil, err
		}
		read, left := float64(store.Int(r, "texts")), float64(store.Int(r, "left_over"))
		out[i] = &pb.Choice{Of: store.Str(r, "id"), Name: titled(r), About: "Labels from a language model", Levels: 1,
			Share: read / max(1, read+left)}
		for _, g := range t.Groups[1:] {
			if g.Parent == "" {
				out[i].Groups++
			} else {
				out[i].Levels = 2
			}
		}
	}
	return out, nil
}

// Tree reads the labels.
func (b ByLabel) Tree(ctx context.Context, of string) (*Tree, error) {
	ctx, st, r, err := b.read(ctx, of)
	if err != nil {
		return nil, err
	}
	return treeOf(ctx, st, r)
}

// read is the row of a labelling, with its store.
func (b ByLabel) read(ctx context.Context, of string) (context.Context, *store.Store, store.Row, error) {
	ctx, st, err := b.Of.Home.In(ctx, scope.Of(ctx))
	if err != nil {
		return ctx, nil, nil, err
	}
	r, err := st.Get(ctx, labellings, of)
	if err == nil && r == nil {
		err = fault.NotFound("there is no labelling %q. ListClusterSources names them", of)
	}
	return ctx, st, r, err
}

// treeOf is the tree of a labelling. Its first group is for what was not read yet.
func treeOf(ctx context.Context, st *store.Store, r store.Row) (*Tree, error) {
	rows, err := st.Rows(ctx, tags, store.Query{Where: expr.Eq("labelling", store.Str(r, "id")),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	under := 0
	out := &Tree{Name: titled(r), Groups: []Label{{ID: waiting, Name: "Not labelled yet"}}}
	for _, l := range rows {
		out.Groups = append(out.Groups, Label{ID: store.Str(l, "id"), Parent: store.Str(l, "parent"),
			Name: store.Str(l, "name"), About: store.Str(l, "about")})
		if store.Str(l, "parent") != "" {
			under++
		}
	}
	out.Version = fmt.Sprintf("%d %d %d", len(rows), under, store.Int(r, "seq"))
	return out, nil
}

// labelCursor is how far somebody read a labelling: the documents up to a step and an id, and its writes up to a
// number.
type labelCursor struct {
	step int64
	id   string
	seq  int64
}

// cursorOf reads a cursor. A new one starts before the first document and at the last write, because the documents are
// read with the labels they have by now.
func cursorOf(s string, seq int64) labelCursor {
	parts := strings.SplitN(s, " ", 3)
	if len(parts) < 3 {
		return labelCursor{step: -1, seq: seq}
	}
	step, err := strconv.ParseInt(parts[0], 10, 64)
	was, wrong := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || wrong != nil {
		return labelCursor{step: -1, seq: seq}
	}
	return labelCursor{step: step, seq: was, id: parts[2]}
}

// String writes it.
func (c labelCursor) String() string {
	return strconv.FormatInt(c.step, 10) + " " + strconv.FormatInt(c.seq, 10) + " " + c.id
}

// Changed reads documents that are new or have another wording first, and those that were labelled after that.
func (b ByLabel) Changed(ctx context.Context, of, after string, limit int) ([]Labelled, string, bool, error) {
	ctx, st, r, err := b.read(ctx, of)
	if err != nil {
		return nil, "", false, err
	}
	c, last, each := cursorOf(after, store.Int(r, "seq")), store.Int(r, "seq"), store.Bool(r, "each")
	rows, err := st.Rows(ctx, places, store.Query{Where: rowsAfter(c.step, c.id),
		Order: []expr.Order{expr.Asc("step"), expr.Asc("id")}, Limit: limit})
	if err != nil {
		return nil, "", false, err
	}
	if len(rows) > 0 {
		end := rows[len(rows)-1]
		c.step, c.id = store.Int(end, "step"), store.Str(end, "id")
	} else if c.seq < last {
		if rows, err = labelledSince(ctx, st, of, each, c.seq); err != nil {
			return nil, "", false, err
		}
		c.seq = min(last, c.seq+seqsAtOnce)
	} else {
		return nil, c.String(), false, nil
	}
	out, err := withLabels(ctx, st, of, each, rows)
	return out, c.String(), true, err
}

// labelledSince are the places of the documents whose texts were labelled in the next writes.
func labelledSince(ctx context.Context, st *store.Store, of string, each bool, seq int64) ([]store.Row, error) {
	some, err := st.Rows(ctx, tagged, store.Query{Where: expr.And(expr.Eq("labelling", of), expr.Gt("seq", seq),
		expr.Le("seq", seq+seqsAtOnce)), Cols: []string{"text"}})
	if err != nil || len(some) == 0 {
		return nil, err
	}
	texts := make([]string, len(some))
	for i, r := range some {
		texts[i] = store.Str(r, "text")
	}
	return st.Rows(ctx, places, store.Query{Where: expr.In(textColumn(each), texts...)})
}

// textColumn is what of a document its label goes by.
func textColumn(each bool) string {
	if each {
		return "id"
	}
	return "wording"
}

// taggedID is the id of the row with the label of a text.
func taggedID(labelling, text string) string { return labelling + " " + text }

// withLabels reads the labels of documents.
func withLabels(ctx context.Context, st *store.Store, of string, each bool, rows []store.Row) ([]Labelled, error) {
	need := map[string]bool{}
	for _, r := range rows {
		need[taggedID(of, store.Str(r, textColumn(each)))] = true
	}
	have, err := st.Rows(ctx, tagged, store.Query{Where: expr.In("id", sortedKeys(need)...)})
	if err != nil {
		return nil, err
	}
	label := make(map[string]string, len(have))
	for _, r := range have {
		label[store.Str(r, "id")] = store.Str(r, "label")
	}
	out := make([]Labelled, len(rows))
	for i, r := range rows {
		l, ok := label[taggedID(of, store.Str(r, textColumn(each)))]
		if !ok {
			l = waiting
		}
		out[i] = Labelled{Doc: store.Str(r, "id"), Label: l}
	}
	return out, nil
}

// The fields that documents carry as groups: the kind of source they came from, what the source says about itself, and
// the fields of a record. Any field works. Those with a few values that come again and again are proposed.

const (
	// The names of fields start with where they are.
	ofSource = "source"
	ofMeta   = "meta:"
	ofRecord = "field:"

	fewNewest  = 400 // documents that are looked at to propose fields
	fewOldest  = 100
	mostFields = 60   // proposed
	leastShare = 0.05 // of the documents that have a proposed field
	mostLabel  = 120  // characters of a value
)

// ByField groups documents by the values of a field.
type ByField struct{ Docs docs.Reader }

// By is the field.
func (ByField) By() pb.By { return pb.By_BY_FIELD }

// Tree says what a field is called. Every value is a group.
func (ByField) Tree(_ context.Context, of string) (*Tree, error) {
	if of == ofSource {
		return &Tree{Name: "Kind of source"}, nil
	}
	for _, where := range []string{ofMeta, ofRecord} {
		if name, ok := strings.CutPrefix(of, where); ok && name != "" {
			return &Tree{Name: name}, nil
		}
	}
	return nil, fault.NotFound("there is no field %q. ListClusterSources names the fields", of)
}

// Changed reads the values of the documents that changed. A document store without a change feed is read again as a
// whole when it has another version.
func (b ByField) Changed(ctx context.Context, of, after string, limit int) ([]Labelled, string, bool, error) {
	q := documents.Query{Current: true, Body: strings.HasPrefix(of, ofRecord)}
	var next string
	more := false
	if b.Docs.Store.Capabilities().Feed {
		changes, err := b.Docs.Changes(ctx, after, limit)
		if err != nil || len(changes) == 0 {
			return nil, after, false, err
		}
		about := map[string]bool{}
		for _, c := range changes {
			about[c.DocID] = true
		}
		q.IDs, next, more = sortedKeys(about), changes[len(changes)-1].Cursor, true
	} else {
		version, err := b.Docs.Version(ctx)
		if err != nil || version == after {
			return nil, after, false, err
		}
		next = version
	}
	ds, err := b.Docs.List(ctx, q)
	if err != nil {
		return nil, "", false, err
	}
	out := make([]Labelled, len(ds))
	for i, d := range ds {
		out[i] = Labelled{Doc: d.ID, Label: valueOf(d, of)}
	}
	return out, next, more, nil
}

// valueOf is the value that a document has for a field, empty for none. Of several it is the first.
func valueOf(d documents.Document, of string) string {
	if of == ofSource {
		return d.SourceType
	}
	name, inMeta := strings.CutPrefix(of, ofMeta)
	name = strings.TrimPrefix(name, ofRecord)
	for _, f := range carried(d, inMeta) {
		if record.Key(f.Path) == name {
			return labelText(f.Value)
		}
	}
	return ""
}

// carried are the fields of a document: what its source says about it, or those of the record it is.
func carried(d documents.Document, inMeta bool) []record.Field {
	if inMeta {
		own := maps.Clone(d.Meta)
		delete(own, record.Meta)
		fields, err := record.FromMap(own)
		if err != nil {
			return nil
		}
		return fields
	}
	about, ok := record.Of(d.Meta)
	if !ok {
		return nil
	}
	var out []record.Field
	for _, f := range record.Read(d.Body, about) {
		out = append(out, f.Field)
	}
	return out
}

// labelText is a value on one line, cut when it is long.
func labelText(v string) string {
	v = strings.Join(strings.Fields(v), " ")
	if r := []rune(v); len(r) > mostLabel {
		return string(r[:mostLabel])
	}
	return v
}

// tried is a field in the documents that were looked at.
type tried struct {
	of, about string
	in        int
	values    map[string]int
	prose     bool
}

// Choices looks at some documents and proposes the fields that make sense as groups.
func (b ByField) Choices(ctx context.Context) ([]*pb.Choice, error) {
	some := map[string]documents.Document{}
	for order, n := range map[string]int{documents.Newest: fewNewest, documents.Oldest: fewOldest} {
		ds, err := b.Docs.List(ctx, documents.Query{Current: true, Order: order, Limit: n, Body: true})
		if err != nil {
			return nil, err
		}
		for _, d := range ds {
			some[d.ID] = d
		}
	}
	seen := map[string]*tried{}
	for _, d := range some {
		look(seen, d)
	}
	var out []*tried
	for _, t := range seen {
		if t.fits(len(some)) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b *tried) int {
		return cmp.Or(cmp.Compare(b.in, a.in), cmp.Compare(len(a.values), len(b.values)), cmp.Compare(a.of, b.of))
	})
	choices := make([]*pb.Choice, 0, len(out))
	for _, t := range out[:min(len(out), mostFields)] {
		tree, err := b.Tree(ctx, t.of)
		if err != nil {
			return nil, err
		}
		choices = append(choices, &pb.Choice{Of: t.of, Name: tree.Name, About: t.about,
			Groups: basic.Int32(len(t.values)),
			Share:  float64(t.in) / float64(len(some))})
	}
	return choices, nil
}

// look counts the values of all fields of a document.
func look(seen map[string]*tried, d documents.Document) {
	note(seen, ofSource, "Where it came from", d.SourceType)
	for _, inMeta := range []bool{true, false} {
		where, about, had := ofRecord, "Field of the record", map[string]bool{}
		if inMeta {
			where, about = ofMeta, "From the source"
		}
		for _, f := range carried(d, inMeta) {
			if key := record.Key(f.Path); !had[key] {
				had[key] = true
				note(seen, where+key, about, f.Value)
			}
		}
	}
}

// ours are the metadata that argus writes itself when a file is uploaded. They can be grouped by and are not proposed.
var ours = []string{"date_source", "upload."}

// note counts one value.
func note(seen map[string]*tried, of, about, value string) {
	v, isOurs := labelText(value), func(name string) bool { return strings.HasPrefix(of, ofMeta+name) }
	if v == "" || slices.ContainsFunc(ours, isOurs) {
		return
	}
	t := seen[of]
	if t == nil {
		t = &tried{of: of, about: about, values: map[string]int{}}
		seen[of] = t
	}
	t.in++
	t.values[v]++
	t.prose = t.prose || record.IsProse(value) || expr.IsDate(v)
}

// fits tells whether a field makes groups: enough documents have it, and its values come again.
func (t *tried) fits(all int) bool {
	n := len(t.values)
	return !t.prose && n >= 2 && n <= mostTopics && t.in >= 2*n && float64(t.in) >= leastShare*float64(all)
}

// Numbers of topics compared. How clearly topics stand apart is measured for many numbers on a sample. For a few
// numbers around the one that somebody looks at, the topics are really made, and the documents that two topics of
// neighbouring numbers share say which topics split and which join.

// mostLevel is the largest number of topics that is compared besides that of the view.
const mostLevel = 40

// mostLevels is how many levels of a tree are compared.
const mostLevels = 6

// Levels compares numbers of topics.
func (s *Service) Levels(ctx context.Context, sc scope.Scope, m *pb.GetClusterLevelsRequest) (*pb.ClusterLevels,
	error) {
	out := &pb.ClusterLevels{}
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		if len(x.g.topics) == 0 {
			return nil
		}
		if x.from.given() {
			return x.levelsOfTree(ctx, out)
		}
		out.Suggested = basic.Int32(x.g.suggested)
		for _, t := range x.trials() {
			out.Trials = append(out.Trials, &pb.Trial{Topics: basic.Int32(t.Topics), Separation: t.Separation})
		}
		return x.levels(ctx, out)
	})
	return out, err
}

// trials measures many numbers of topics, once for a corpus.
func (x *sight) trials() []Trial {
	if _, ok := x.c.trials[x.g.from]; !ok {
		x.c.trials[x.g.from] = Try(x.g.points, x.c.topicer)
	}
	return x.c.trials[x.g.from]
}

// levels makes the topics for the numbers around the one of the view, and says how they flow into each other.
func (x *sight) levels(ctx context.Context, out *pb.ClusterLevels) error {
	var before *grouped
	for _, n := range numbersAround(len(x.g.topics), len(x.g.points.Vectors)) {
		g := x.g
		if n != len(x.g.topics) {
			v := x.g.view
			v.topics = n
			var err error
			if g, err = x.group(ctx, v, x.g.from); err != nil {
				return err
			}
		}
		o := &sight{s: x.s, st: x.st, c: x.c, g: g, model: x.model, reading: x.reading, pins: x.pins, from: x.from,
			whole: x.whole}
		l := &pb.Level{Topics: basic.Int32(len(g.topics))}
		for t, d := range g.topics {
			name, _, err := o.called(ctx, t)
			if err != nil {
				return err
			}
			l.Groups = append(l.Groups, &pb.Part{Id: o.topicID(t), Name: name, Documents: basic.Int32(d.Texts)})
		}
		if before != nil {
			out.Flows = append(out.Flows, flows(len(out.Levels)-1, before, g)...)
		}
		out.Levels, before = append(out.Levels, l), g
	}
	return nil
}

// levelsOfTree says how the documents spread from one level of the tree to the next. A field has no levels.
func (x *sight) levelsOfTree(ctx context.Context, out *pb.ClusterLevels) error {
	deep := x.whole.labels[labelsKey(x.g.by, x.g.of)].levels(x.g.below())
	all := *x
	all.c = x.whole
	var before *split
	for level := 1; level <= min(deep, mostLevels); level++ {
		v := x.g.view
		v.level = level
		c, _, err := all.divided(ctx, v, true)
		if err != nil {
			return err
		}
		l := &pb.Level{Topics: basic.Int32(len(c.split.piles)), Level: basic.Int32(level)}
		for _, p := range c.split.piles {
			l.Groups = append(l.Groups, &pb.Part{Name: p.named(v.by), Documents: basic.Int32(p.n)})
		}
		if before != nil {
			out.Flows = append(out.Flows, before.flows(level-2, c.split)...)
		}
		out.Levels, before = append(out.Levels, l), c.split
	}
	return nil
}

// flows counts the documents that the groups of two levels share.
func (s *split) flows(level int, next *split) []*pb.Flow {
	n := map[[2]int]int{}
	for doc, a := range s.leaf {
		if b := next.leaf[doc]; a >= 0 && b >= 0 {
			n[[2]int{s.part[a], next.part[b]}]++
		}
	}
	return flowing(level, n)
}

// numbersAround are some numbers of topics below and above one, in order.
func numbersAround(n, points int) []int {
	out := []int{n}
	for _, by := range []float64{0.5, 0.75, 1.5, 2} {
		k := int(math.Round(float64(n) * by))
		if k >= 1 && k <= min(mostLevel, points) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// flows counts the documents that the topics of two groupings share. Both have the same patterns.
func flows(level int, a, b *grouped) []*pb.Flow {
	n := map[[2]int]int{}
	for i, p := range a.patterns {
		n[[2]int{a.topicOf[i], b.topicOf[i]}] += p.Texts
	}
	return flowing(level, n)
}

// flowing writes how many documents go from each group of a level to each of the next.
func flowing(level int, n map[[2]int]int) []*pb.Flow {
	out := make([]*pb.Flow, 0, len(n))
	for k, texts := range n {
		out = append(out, &pb.Flow{Level: basic.Int32(level), From: basic.Int32(k[0]), To: basic.Int32(k[1]),
			Documents: basic.Int32(texts)})
	}
	slices.SortFunc(out, func(x, y *pb.Flow) int {
		return cmp.Or(cmp.Compare(x.From, y.From), cmp.Compare(x.To, y.To))
	})
	return out
}
