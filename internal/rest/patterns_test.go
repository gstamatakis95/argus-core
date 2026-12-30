// Tests of facts from patterns over the real domains: a pattern is read once, its documents become records, a person
// switches the facts on, new documents follow, and everything can be taken back. No model is at hand but a stand-in.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// answering is a language model with an answer for each step. It keeps what it was asked.
type answering struct {
	answers map[string]string
	asked   map[string]string
	calls   int
}

// Generate gives the answer of the step.
func (m *answering) Generate(_ context.Context, q *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	step := q.Context.Step
	m.calls++
	m.asked[step] = q.Messages[0].Content[0].GetText()
	var v map[string]any
	if err := json.Unmarshal([]byte(m.answers[step]), &v); err != nil {
		return nil, fmt.Errorf("no answer for %s", step)
	}
	st, err := structpb.NewStruct(v)
	return &gatewayv1.GenerateResponse{Structured: st}, err
}

// scripts gives the clusters a language model with answers.
func (l client) scripts(answers map[string]string) *answering {
	m := &answering{answers: answers, asked: map[string]string{}}
	l.d.Clusters.LLM = m
	kset.InstallLLM(nil)
	return m
}

// failure adds a message about a failed login.
func (l client) failure(n int, ref string) string {
	l.t.Helper()
	var d map[string]any
	raw := l.do(201, "POST", "/documents", nil, map[string]any{"format": "text", "ref": ref, "content": fmt.Sprintf(
		"Login failed for user %s from 10.0.0.%d on host web-%d after %d attempts.\nThe account stays open.",
		[]string{"anna", "bert", "carl", "dora", "emil", "faye", "gina", "hugo"}[n%8], n, n%3, 3+n%5)})
	if err := json.Unmarshal(raw, &d); err != nil {
		l.t.Fatal(err)
	}
	id, _ := d["id"].(string)
	return id
}

// failures adds some of them and pins their pattern.
func (l client) failures(n int) ([]string, *pb.Pin) {
	l.t.Helper()
	var ids []string
	for i := range n {
		ids = append(ids, l.failure(i+1, fmt.Sprintf("login-%d", i+1)))
	}
	got := l.clusters(`{"topics":1}`)
	pin := &pb.Pin{}
	l.want(l.grouped("PinCluster", fmt.Sprintf(`{"view":{"topics":1},"id":%q}`, got.Topics[0].Patterns[0].Id),
		pin) == 200, "not pinned")
	return ids, pin
}

// reads reads a pinned pattern and returns the kind of records that came of it.
func (l client) reads(body string) *recordsv1.Kind {
	l.t.Helper()
	pin := &pb.Pin{}
	l.want(l.grouped("ReadPattern", body, pin) == 200 && pin.RecordKindId != "", "not read: %v", pin)
	l.follows(clusters.FollowKind)
	l.follow()
	for _, k := range l.kinds().Kinds {
		if k.Id == pin.RecordKindId {
			return k
		}
	}
	l.t.Fatalf("no kind %s", pin.RecordKindId)
	return nil
}

// ruled are the rules of a kind as text.
func ruled(k *recordsv1.Kind) string {
	var out []string
	for _, r := range k.Rules {
		s := r.Field + "=" + strings.ToLower(strings.TrimPrefix(r.Goes.String(), "GOES_")) + ":" + r.Name
		if r.About != "" {
			s += "@" + r.About
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// TestFactsFromAPattern reads a pattern without a model, switches its facts on, and follows its documents.
func TestFactsFromAPattern(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	ids, pin := l.failures(12)
	k := l.reads(fmt.Sprintf(`{"pinId":%q}`, pin.Id))
	l.want(k.Name == "Login failed" && !k.Active && k.Records == 12 && k.OfTexts, "kind %v", k)
	l.want(ruled(k) == "from_ip=thing:IP address host=thing:Host user=thing:User", "rules %s", ruled(k))
	l.want(len(l.stated()) == 0, "facts before anybody said so: %v", l.stated())
	l.want(l.find(`{"field":"host","values":["web-1"]}`).Total == 4, "not filtered")
	one := &recordsv1.Record{}
	l.want(l.recorded("GetRecord", fmt.Sprintf(`{"id":%q}`, ids[0]), one) == 200 && len(one.Values) == 4, "%v", one)

	k.Rules = append(k.Rules, &recordsv1.Rule{Field: "attempts", Goes: recordsv1.Goes_GOES_FACT, Name: "attempts"})
	k.Active, k.NameField = true, "from_ip"
	l.setKind(k)
	facts := l.stated()
	l.want(len(facts) == 12*4, "%d facts: %s", len(facts), strings.Join(facts, "\n"))
	l.has("10.0.0.1 | user | bert", "10.0.0.1 | host | web-1", "10.0.0.1 | attempts | 4")

	l.failure(40, "login-40")
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	l.follow()
	l.has("10.0.0.40 | user | anna", "10.0.0.40 | host | web-1")
	l.failure(41, "login-40")
	l.follows(clusters.FollowKind)
	l.follow()
	l.has("10.0.0.41 | host | web-2")

	out := &pb.Pin{}
	l.want(l.grouped("ChangePin", fmt.Sprintf(`{"pinId":%q,"leaveOutIds":[%q]}`, pin.Id, ids[0]), out) == 200 &&
		out.Documents == 12 && out.LeftOut == 1, "left out: %v", out)
	l.follows(clusters.FollowKind)
	l.follow()
	l.want(!slices.Contains(l.stated(), "10.0.0.1 | host | web-1"), "a document that was left out still says it")
	l.want(l.grouped("ChangePin", fmt.Sprintf(`{"pinId":%q,"putBackIds":[%q]}`, pin.Id, ids[0]), out) == 200, "back")
	l.follows(clusters.FollowKind)
	l.follow()
	l.has("10.0.0.1 | host | web-1")

	l.want(l.grouped("ReadPattern", fmt.Sprintf(`{"pinId":%q}`, pin.Id), out) == 400, "read twice")
	l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), &pb.UnpinClusterResponse{}) == 200, "unpin")
	l.follow()
	l.want(len(l.stated()) == 0 && len(l.kinds().Kinds) == 0 && l.find("").Total == 0, "left: %v", l.stated())
}

// TestAPatternLeadsToRecords has a person say that a field of a pattern names people that are records themselves.
func TestAPatternLeadsToRecords(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	var users []map[string]any
	for i, name := range []string{"anna", "bert", "carl", "dora", "emil", "faye", "gina", "hugo"} {
		users = append(users, map[string]any{"login": name, "name": "Person " + strings.ToUpper(name[:1]),
			"team": []string{"sales", "support"}[i%2], "since": "2025-03-01"})
	}
	l.drop("users.jsonl", users...)
	_, pin := l.failures(12)
	k := l.reads(fmt.Sprintf(`{"pinId":%q}`, pin.Id))
	at := slices.IndexFunc(k.Rules, func(r *recordsv1.Rule) bool { return r.Field == "user" })
	l.want(at >= 0, "rules %s", ruled(k))
	k.Rules[at].RecordKind = l.kindCalled("User").Id
	k.Active, k.NameField = true, "from_ip"
	l.setKind(k)
	l.has("10.0.0.1 | user | Person B", "10.0.0.1 | host | web-1")
	l.lacks("10.0.0.1 | user | bert")
	l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), &pb.UnpinClusterResponse{}) == 200, "unpin")
	l.follow()
	l.want(!slices.Contains(l.stated(), "10.0.0.1 | user | Person B"), "left: %v", l.stated())
	l.has("Person B | team | support")
}

// TestAModelReadsAPattern has a model name the fields in one call, and reads the pattern again without it.
func TestAModelReadsAPattern(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	_, pin := l.failures(9)
	ask := fmt.Sprintf(`{"pinId":%q,"useModel":true,"again":true}`, pin.Id)
	l.want(l.grouped("ReadPattern", ask, &pb.Pin{}) == 400, "asked a model that is not there")
	m := l.scripts(map[string]string{"read_pattern": `{"name":"Failed login","fields":[
		{"number":1,"name":"Account","goes":"thing","called":"User","about":0},
		{"number":2,"name":"source IP","goes":"fact","called":"last address","about":1},
		{"number":3,"name":"server","goes":"thing","called":"Machine","about":0},
		{"number":4,"name":"","goes":"nothing","called":"","about":0},
		{"number":9,"name":"nobody asked","goes":"fact","called":"x","about":0}]}`})
	k := l.reads(ask)
	l.want(m.calls == 1 && strings.Contains(m.asked["read_pattern"], "attempts"), "%d calls: %v", m.calls, m.asked)
	l.want(k.Name == "Failed login" && k.Records == 9, "kind %v", k)
	l.want(ruled(k) == "account=thing:User server=thing:Machine source_ip=fact:last address@account", "%s", ruled(k))
	k.Active = true
	l.setKind(k)
	l.has("dora | last address | 10.0.0.3")

	k = l.reads(fmt.Sprintf(`{"pinId":%q,"again":true}`, pin.Id))
	l.want(k.Name == "Login failed" && k.Records == 9 && len(l.kinds().Kinds) == 1, "kinds %v", l.kinds())
	l.want(len(l.stated()) == 0, "facts of the first reading stay: %v", l.stated())
}
