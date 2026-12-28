// The options of a run of answer tests, as they reach Ask.

package core

import (
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
)

// TestAskOptionsReachAsk reads Reflect, a limit and a source out of the options of a run, and nothing out of none.
func TestAskOptionsReachAsk(t *testing.T) {
	o := &pb.AskOptions{Mode: askv1.AnswerMode_ANSWER_MODE_REFLECT, Limits: &askv1.Limits{Tokens: 9000},
		Include: &askv1.Include{Summaries: proto.Bool(false)}}
	got := optionsOf(o)
	if err := (testAnswerer{}).Check(o); err != nil || !got.Reflect || got.Summaries == nil || *got.Summaries {
		t.Errorf("%+v (%v)", got, err)
	}
	if err := (testAnswerer{}).Check(nil); err != nil || optionsOf(nil).Reflect {
		t.Errorf("a run without options: %v", err)
	}
}
