// What people say about a document: its limits, its parts, and what a part asks for.

package livedocs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

const (
	maxDocuments = 200 // in one namespace, since each change of the graph has them all checked
	maxSections  = 12
	maxName      = 200
	maxPrompt    = 900
	maxOwnWords  = 20000

	standardBudget = 0.25
	mostBudget     = 20
	standardWait   = 30 // minutes between two refreshes with a model
	mostWait       = 7 * 24 * 60

	// whole is the id of the only section of a document without sections.
	whole = "whole"
)

// checked tidies a definition and refuses one that cannot be written. New sections get an id.
func checked(d *pb.Definition) (*pb.Definition, error) {
	d = proto.CloneOf(d)
	if d == nil {
		return nil, fault.Invalid("describe the document")
	}
	d.Name, d.Prompt = strings.TrimSpace(d.Name), strings.TrimSpace(d.Prompt)
	switch {
	case d.Name == "":
		return nil, fault.Invalid("a document needs a name")
	case d.Prompt == "":
		return nil, fault.Invalid("say what the document is about")
	case tooLong(d.Name, maxName), tooLong(d.Prompt, maxPrompt):
		return nil, fault.Invalid("a name has at most %d characters and a description %d", maxName, maxPrompt)
	}
	if err := limits(d); err != nil {
		return nil, err
	}
	if d.AsOf != "" {
		at, err := bitemporal.NormTime(d.AsOf)
		if err != nil {
			return nil, fault.Invalid("%s", err.Error())
		}
		d.AsOf = at[:min(10, len(at))]
	}
	if d.Refresh == pb.RefreshMode_REFRESH_MODE_UNSPECIFIED {
		d.Refresh = pb.RefreshMode_REFRESH_MODE_ON_CHANGE
	}
	return d, checkSections(d.Sections)
}

// limits refuses what goes past the limits of a document.
func limits(d *pb.Definition) error {
	switch {
	case len(d.Sections) > maxSections:
		return fault.Invalid("a document has at most %d sections", maxSections)
	case !(d.BudgetUsd >= 0 && d.BudgetUsd <= mostBudget) || math.IsNaN(d.BudgetUsd):
		return fault.Invalid("the budget of a refresh is between 0 and %d dollars", mostBudget)
	case d.MinMinutes < 0 || d.MinMinutes > mostWait:
		return fault.Invalid("the time between refreshes is at most a week")
	case d.Include != nil && !restsOnSomething(d):
		return fault.Invalid("a document needs something to rest on: facts, passages, summaries or inferred")
	case !(d.GetInclude().GetMinConfidence() >= 0 && d.GetInclude().GetMinConfidence() <= 1):
		return fault.Invalid("the lowest confidence is between 0 and 1")
	}
	return nil
}

// tooLong tells whether a text has more characters than allowed.
func tooLong(s string, most int) bool { return utf8.RuneCountInString(s) > most }

// restsOnSomething tells whether a definition leaves any kind of source.
func restsOnSomething(d *pb.Definition) bool {
	for _, on := range []*bool{d.Include.Facts, d.Include.Passages, d.Include.Summaries, d.Include.Inferred} {
		if on == nil || *on {
			return true
		}
	}
	return false
}

// checkSections tidies sections and gives new ones an id.
func checkSections(all []*pb.SectionDefinition) error {
	seen := map[string]bool{}
	for i, x := range all {
		x.Title, x.Prompt = strings.TrimSpace(x.Title), strings.TrimSpace(x.Prompt)
		if x.Title == "" {
			return fault.Invalid("section %d needs a title", i+1)
		}
		if tooLong(x.Title, maxName) || tooLong(x.Prompt, maxPrompt) {
			return fault.Invalid("section %d is too long: a title has at most %d characters and a description %d",
				i+1, maxName, maxPrompt)
		}
		if x.Id == "" {
			x.Id = textutil.NewID("lds")
		}
		if seen[x.Id] {
			return fault.Invalid("two sections have the id %s", x.Id)
		}
		seen[x.Id] = true
	}
	return nil
}

// partsOf are the sections to write: those of the definition, or one for the whole document.
func partsOf(d *pb.Definition) []*pb.SectionDefinition {
	if len(d.Sections) == 0 {
		return []*pb.SectionDefinition{{Id: whole}}
	}
	return d.Sections
}

// taskOf is the task of writing one part.
func taskOf(d *pb.Definition, p *pb.SectionDefinition) Task {
	t := Task{Document: d.Name, About: d.Prompt, Title: p.Title, Asks: p.Prompt, AsOf: d.AsOf,
		UseModel: !d.RulesOnly, Include: d.Include, Models: d.Models, Budget: cmp.Or(d.BudgetUsd, standardBudget)}
	if p.Id != whole && p.Prompt == "" {
		t.Asks = p.Title
	}
	for _, o := range partsOf(d) {
		if o.Id != p.Id {
			t.Others = append(t.Others, o.Title)
		}
	}
	return t
}

// styleOf is a mark of what people say about how documents read, empty when no model writes this one.
func styleOf(ctx context.Context, d *pb.Definition) string {
	if d.RulesOnly {
		return ""
	}
	own := guidance.Add(ctx, guidance.Standard(ctx, guidance.Documents), guidance.Documents)
	sum := sha256.Sum256([]byte(own))
	return hex.EncodeToString(sum[:8])
}

// asked is a mark of everything that decides what a part says, except its sources. When it changes the part is written
// again.
func asked(d *pb.Definition, p *pb.SectionDefinition) (string, error) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(&pb.Definition{Prompt: d.Prompt, AsOf: d.AsOf,
		Include: d.Include, Models: d.Models, RulesOnly: d.RulesOnly,
		Sections: []*pb.SectionDefinition{{Title: p.Title, Prompt: p.Prompt}}})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]), err
}
