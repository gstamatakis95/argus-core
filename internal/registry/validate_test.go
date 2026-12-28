// The exported shapes on a recorded graph, against pySHACL's report (testdata/shacl_report.json).

package registry

import (
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf/shacl"
)

// TestExportedShapesAgreeWithPySHACL validates the recorded graph and compares what was found wrong. The wording of
// the messages is our own.
func TestExportedShapesAgreeWithPySHACL(t *testing.T) {
	var want struct {
		Data    string `json:"data"`
		Results []struct {
			Focus, Path, Component string
			Value                  *string
		} `json:"results"`
	}
	golden(t, "shacl_report.json", &want)
	data, err := rdf.ReadTurtle(want.Data, "")
	require(t, err == nil, "the recorded data", err)
	shapes, err := shacl.Parse(ToSHACL(exportOntology(t)))
	require(t, err == nil, "the exported shapes", err)
	rep, err := shacl.Validate(t.Context(), data, shapes, nil)
	require(t, err == nil, "the validation", err)
	var got, expected []string
	for _, r := range rep.Results {
		value := "None"
		if r.Value != nil {
			value = r.Value.Value
		}
		path := "None"
		if r.Path != nil {
			path = r.Path.IRI.Value
		}
		got = append(got, strings.Join([]string{r.Focus.Value, path, r.Component, value}, " | "))
	}
	for _, r := range want.Results {
		value := "None"
		if r.Value != nil {
			value = *r.Value
		}
		expected = append(expected, strings.Join([]string{r.Focus, r.Path, r.Component, value}, " | "))
	}
	slices.Sort(got)
	slices.Sort(expected)
	check(t, slices.Equal(got, expected), "the report", strings.Join(got, "\n"))
	found, err := checkSHACL(t.Context(), rdf.NewGraph(), exportOntology(t))
	check(t, err == nil && len(found) == 0, "an empty graph conforms", found)
}
