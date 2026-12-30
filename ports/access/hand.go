// Whose hand a change is made with. An agent's work is live at once, and it stays apart from a person's: it is not
// marked as reviewed, it is not locked against later runs, it teaches extraction no rule, and it does not go
// against what a person confirmed. Every domain that writes for a caller asks here, so that this holds however an agent
// came in.

package access

import "context"

// Agent is the Kind of a caller that is an agent with an account of its own.
const Agent = "agent"

// OnlyPerson is what an agent is told when it tries to confirm something.
const OnlyPerson = "only a person confirms or decides here. Make the change itself instead, or leave it to a person. " +
	"If the person you work for, whose sign-in you use, just told you to decide this, send it again with " +
	"decided_by_person"

// Yields is what an agent is told when it tries to change what a person made or confirmed.
const Yields = "a person made or confirmed this, so an agent does not change it. Say what is wrong with " +
	"report_wrong_answer or in a comment, and a person decides. If the person you work for, whose sign-in you use, " +
	"just told you to change it, send it again with decided_by_person"

// handKey is the context key of the hand that makes a change.
type handKey struct{}

// Through returns a context whose changes come in through the agent tools. With decided, the person who signed in made
// the decision and the agent only passes it on.
func Through(ctx context.Context, decided bool) context.Context {
	return context.WithValue(ctx, handKey{}, decided)
}

// Decided tells whether a change came in through the agent tools as the decision of the person who signed in.
func Decided(ctx context.Context) bool {
	decided, _ := ctx.Value(handKey{}).(bool)
	return decided
}

// ByAgent tells whether an agent makes the changes of a context: one that is a member of its own, whatever it says, or
// one that uses the sign-in of a person who did not decide this.
func ByAgent(ctx context.Context) bool {
	if p, ok := PrincipalOf(ctx); ok && p.Kind == Agent {
		return true
	}
	decided, through := ctx.Value(handKey{}).(bool)
	return through && !decided
}

// Hand is the kind of author to write down where a caller changes something: human or agent.
func Hand(ctx context.Context) string {
	if ByAgent(ctx) {
		return Agent
	}
	return "human"
}

// HandOf is the kind of author of a change that says it is of a kind. A person's edit is an agent's when an agent makes
// the call: it locks nothing and is refused where a person locked something.
func HandOf(ctx context.Context, kind string) string {
	if kind == "human" {
		return Hand(ctx)
	}
	return kind
}
