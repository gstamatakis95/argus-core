// Agents can do what people can: every route and every call over a contract is an operation of the catalogue, does the
// same as one, or is left out for a reason that is written down.

package rest

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/gstamatakis95/argus-core/internal/core"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/offline"
	"github.com/gstamatakis95/argus-core/internal/operations"
	ports "github.com/gstamatakis95/argus-core/ports/operations"
)

// paramRe is a parameter of a path. The routes and the contract call some of them by different names.
var paramRe = regexp.MustCompile(`{\w+}`)

// plain is an address without the names of its parameters.
func plain(at string) string {
	return paramRe.ReplaceAllString(at, "{}")
}

// servedByCore lists every route of the API and of the contract, and every call of the mounted services.
func servedByCore(t *testing.T) map[string]bool {
	t.Helper()
	offline.Models(t)
	d, err := core.Open(t.Context(), core.Options{URL: dbtest.Database(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	out := map[string]bool{}
	for _, p := range New(d, Options{}).served {
		out[plain(p)] = true
	}
	raw, err := os.ReadFile("../../contracts/ui-api.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range doc.Paths {
		for m := range methods {
			out[plain(strings.ToUpper(m)+" "+path)] = true
		}
	}
	for _, mount := range d.Mounts() {
		path, _ := mount()
		name := strings.Trim(path, "/")
		s, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name))
		if err != nil {
			t.Fatal(err)
		}
		ms := s.(protoreflect.ServiceDescriptor).Methods()
		for i := range ms.Len() {
			out[name+"/"+string(ms.Get(i).Name())] = true
		}
	}
	return out
}

// TestAgentsReachEverything fails when a route or a call is added and the catalogue does not name it, and when the
// catalogue names one that is gone.
func TestAgentsReachEverything(t *testing.T) {
	c, served, tools := operations.Core(), servedByCore(t), map[string]bool{}
	known := map[string]bool{}
	for _, a := range c.Areas {
		for _, o := range a.Operations {
			known[plain(o.At)], tools[o.Name] = true, true
		}
	}
	for _, x := range (&API{d: &core.Domains{}}).Tools().Tools() {
		tools[x.Name] = true
	}
	for at, name := range c.Same {
		known[plain(at)] = true
		if !tools[name] {
			t.Errorf("%s is said to be the same as %s, which does not exist", at, name)
		}
	}
	for at, why := range c.LeftOut {
		known[plain(at)] = true
		if why == "" {
			t.Errorf("%s is left out without a reason", at)
		}
	}
	for at := range served {
		if !known[at] {
			t.Errorf("agents cannot reach %s: name it in internal/operations/catalogue.json", at)
		}
	}
	for at := range known {
		if !served[at] {
			t.Errorf("the catalogue names %s, which is not served", at)
		}
	}
	if len(served) < 300 {
		t.Errorf("only %d routes and calls were looked at", len(served))
	}
}

// TestNoOperationTakesAnAuthor checks that an agent is never asked to say whose name a change goes under.
func TestNoOperationTakesAnAuthor(t *testing.T) {
	for _, a := range operations.Core().Areas {
		for _, o := range a.Operations {
			props, _ := o.Input["properties"].(map[string]any)
			if props["reviewer"] != nil || props["author"] != nil {
				t.Errorf("%s asks who acts", o.Name)
			}
			if m, _ := ports.Route(o.At); m == "GET" && !o.Reads {
				t.Errorf("%s only reads and does not say so", o.Name)
			}
		}
	}
}
