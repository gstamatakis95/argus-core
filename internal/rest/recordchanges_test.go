// Tests of what becomes of records when their texts, their files or their kinds change in ways that are easy to get
// wrong. The helpers are in records_test.go.

package rest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// TestAnItemThatMovesInItsListStays drops six alerts, sends their tags to the graph, and drops the file again with
// the tags of one alert in another order, or with one more tag in front. The alert still has every tag, so
// the graph must too.
func TestAnItemThatMovesInItsListStays(t *testing.T) {
	for name, tags := range map[string][]string{"turned": {"t1", "auth"}, "one in front": {"new", "auth", "t1"}} {
		d, srv := serve(t)
		l := client{t: t, d: d, srv: srv}
		l.drop("alerts.jsonl", someAlerts(6)...)
		k := l.kinds().Kinds[0]
		k.Rules = append(k.Rules, &pb.Rule{Field: "tags[]", Goes: pb.Goes_GOES_THING, Name: "Tag"})
		k.NameField = "id"
		l.setKind(k)
		l.has("A-1 | tags | auth", "A-1 | tags | t1")
		newer := someAlerts(6)
		newer[1]["tags"] = tags
		l.drop("alerts.jsonl", newer...)
		l.follow()
		var got []string
		for _, f := range l.stated() {
			if strings.HasPrefix(f, "A-1 | tags") {
				got = append(got, f)
			}
		}
		for _, tag := range tags {
			if !slices.Contains(got, "A-1 | tags | "+tag) {
				t.Errorf("%s: the record has the tag %s, the graph has only %q", name, tag, got)
			}
		}
	}
}

// storedOnly stores a file as a load does, without following the documents for the facts, and runs the records job.
func (l client) storedOnly(name string, objects ...map[string]any) {
	l.t.Helper()
	var b strings.Builder
	for _, o := range objects {
		raw, _ := json.Marshal(o)
		b.Write(append(raw, '\n'))
	}
	ctx := core.FollowLater(scope.With(l.t.Context(), scope.Default))
	view, err := l.d.Ingest.Read(ctx, ingest.Drop{Name: name, Data: []byte(b.String()), By: "tester"})
	l.want(err == nil && view.Status == "done", "%s: %v", name, err)
	l.follow()
}

// TestTwoNewerTextsBeforeTheirFactsAreFollowed changes a record twice. The second text has neither the field
// sensor_build nor the tag t1.
func TestTwoNewerTextsBeforeTheirFactsAreFollowed(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	k := l.kinds().Kinds[0]
	k.Rules = append(k.Rules, &pb.Rule{Field: "tags[]", Goes: pb.Goes_GOES_THING, Name: "Tag"},
		&pb.Rule{Field: "sensor_build", Goes: pb.Goes_GOES_FACT, Name: "build"})
	k.NameField = "id"
	l.setKind(k)
	second := someAlerts(6)
	second[1]["score"] = 999
	l.storedOnly("alerts.jsonl", second...)
	third := someAlerts(6)
	third[1]["score"] = 1000
	delete(third[1], "sensor_build")
	third[1]["tags"] = []string{"auth", "zzz"}
	l.storedOnly("alerts.jsonl", third...)
	if err := d.Catch(t.Context(), scope.Default); err != nil {
		t.Fatal(err)
	}
	l.follow()
	for _, f := range l.stated() {
		if f == "A-1 | build | b7" || f == "A-1 | tags | t1" {
			t.Errorf("the record no longer says it, the graph still does: %s", f)
		}
	}
}

// TestEveryRecordOfAFileIsKept drops two files.
func TestEveryRecordOfAFileIsKept(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	view, err := l.d.Ingest.Read(scope.With(l.t.Context(), scope.Default), ingest.Drop{Name: "n.jsonl",
		Data: []byte("{\"id\":1,\"mass\":1}\n{\"id\":2,\"mass\":1e400}\n"), By: "tester"})
	if err != nil || view.Status != "done" {
		t.Errorf("a number with a large exponent: %v %s %s", err, view.Status, *view.Error)
	}
	l.drop("mix.jsonl", map[string]any{"id": "x", "colour": "blue"}, map[string]any{"id": "x", "colour": "green"},
		map[string]any{"id": "x (2)", "colour": "black"})
	if got := l.find(`{"field":"colour","test":"TEST_HAS"}`).Total; got != 3 {
		t.Errorf("%d records of 3", got)
	}
}

// TestAKindIsLearnedOnAfterAnUndo switches the kind of the tickets off and takes that back. The customers come later.
func TestAKindIsLearnedOnAfterAnUndo(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("tickets.jsonl", tickets(12)...)
	k := l.kindCalled("Ticket")
	k.Active = false
	l.setKind(l.setKind(k).Before)
	l.drop("customers.jsonl", customers(6)...)
	if !slices.Contains(l.stated(), "Problem 0 | customer | Juniper Foods") {
		t.Errorf("the tickets are not linked to the customers, the author of the kind is %v",
			l.kindCalled("Ticket").Author)
	}
}

// TestAFieldWithoutLettersGetsNoRule lists the kind that argus proposed and sends it back switched off.
func TestAFieldWithoutLettersGetsNoRule(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	var objs []map[string]any
	for i := range 12 {
		objs = append(objs, map[string]any{"id": fmt.Sprintf("A-%d", i), "title": fmt.Sprintf("Thing %d", i),
			"severity": []string{"high", "low"}[i%2], "%": []string{"red", "green"}[i%2]})
	}
	l.drop("alerts.jsonl", objs...)
	k := l.kinds().Kinds[0]
	for _, r := range k.Rules {
		if r.Name == "" {
			t.Errorf("the rule for the field %q has no name", r.Field)
		}
	}
	k.Active = false
	body, _ := protojson.Marshal(&pb.SetKindRequest{Kind: k})
	if code := l.recorded("SetKind", string(body), &pb.SetKindResponse{}); code != http.StatusOK {
		t.Errorf("switching the kind off as it was listed: %d", code)
	}
}

// TestAPageBehindTheLastRecordIsEmpty asks for pages that are gone, one of them behind the largest number.
func TestAPageBehindTheLastRecordIsEmpty(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("alerts.jsonl", someAlerts(6)...)
	for _, cursor := range []string{"6", "50", "9223372036854775807"} {
		out := &pb.FindRecordsResponse{}
		code := l.recorded("FindRecords", `{"page":{"size":4,"cursor":"`+cursor+`"}}`, out)
		if code != http.StatusOK || out.Total != 6 || len(out.Records) != 0 || out.GetPage().GetNext() != "" {
			t.Errorf("cursor %s: status %d, %v", cursor, code, out)
		}
	}
}
