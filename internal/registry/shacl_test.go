// The SHACL validator against pySHACL's report over the same shapes and data (testdata/shacl_report.json).

package registry

import (
	"sort"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/registry/rdf"
)

// inListSorted sorts the items of an "in list" message, whose order pySHACL takes from a set.
func inListSorted(m string) string {
	i := strings.Index(m, " not in list [")
	if i < 0 {
		return m
	}
	items := strings.Split(strings.TrimSuffix(m[i+len(" not in list ["):], "]"), ", ")
	sort.Strings(items)
	return m[:i] + " not in list [" + strings.Join(items, ", ") + "]"
}

// TestSHACLMatchesPySHACL validates the recorded data graph and compares every result.
func TestSHACLMatchesPySHACL(t *testing.T) {
	var want struct {
		Data     string `json:"data"`
		Conforms bool   `json:"conforms"`
		Results  []struct {
			Focus, Path, Message, Severity, Component string
			Value                                     *string
		} `json:"results"`
	}
	golden(t, "shacl_report.json", &want)
	data, err := rdf.ParseNTriples(want.Data)
	if err != nil {
		t.Fatal(err)
	}
	Bind(data)
	rep := ValidateSHACL(data, ToSHACL(exportOntology(t)))
	key := func(focus, path, msg, comp string, value *string) string {
		v := "None"
		if value != nil {
			v = *value
		}
		return strings.Join([]string{focus, path, inListSorted(msg), comp, v}, " | ")
	}
	var got, exp []string
	for _, r := range rep.Results {
		path := "None"
		if r.Path != nil {
			path = r.Path.Value
		}
		var v *string
		if r.Value != nil {
			v = &r.Value.Value
		}
		got = append(got, key(r.Focus.Value, path, r.Message, r.Component, v))
		if r.Severity != rdf.SH+"Violation" {
			t.Errorf("severity %s", r.Severity)
		}
	}
	for _, r := range want.Results {
		exp = append(exp, key(r.Focus, r.Path, r.Message, r.Component, r.Value))
	}
	sort.Strings(got)
	sort.Strings(exp)
	if strings.Join(got, "\n") != strings.Join(exp, "\n") || rep.Conforms != want.Conforms {
		t.Errorf("report differs\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(exp, "\n"))
	}
	if ok := ValidateSHACL(Bind(rdf.NewGraph()), ToSHACL(exportOntology(t))); !ok.Conforms {
		t.Error("an empty data graph does not conform")
	}
}
