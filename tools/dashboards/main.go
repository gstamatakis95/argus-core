// Command dashboards writes the Grafana dashboards in dashboards/grafana from the tables in boards.go. Run it after a
// change there, and with -check in CI. A panel names a metric the way the catalogue does, so one that nobody sends
// stops the program, and so does a metric of the catalogue that no panel shows.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// folder is where the dashboards are.
const folder = "dashboards/grafana"

// main writes the files, or with -check says which are out of date.
func main() {
	check := flag.Bool("check", false, "change nothing, and fail when a file is out of date")
	flag.Parse()
	if err := run(folder, *check); err != nil {
		fmt.Fprintln(os.Stderr, "dashboards:", err)
		os.Exit(1)
	}
}

// run writes or checks every dashboard in a folder.
func run(dir string, check bool) error {
	files, err := render()
	if err != nil {
		return err
	}
	for name, want := range files {
		path := filepath.Join(dir, name)
		if check {
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				return fmt.Errorf("%s is out of date, run go run ./tools/dashboards", path)
			}
			continue
		}
		if err := os.WriteFile(path, want, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// render is every dashboard as JSON by file name.
func render() (map[string][]byte, error) {
	d := &drawer{shown: map[string]bool{}}
	out := map[string][]byte{}
	for _, b := range boards(d) {
		raw, err := b.json()
		if err != nil {
			return nil, err
		}
		out[b.file+".json"] = raw
	}
	for name := range telemetry.Metrics {
		if !d.shown[name] {
			d.problems = append(d.problems, name+" is on no dashboard, add a panel to tools/dashboards/boards.go")
		}
	}
	if slices.Sort(d.problems); len(d.problems) > 0 {
		return nil, fmt.Errorf("%d problems, the first: %s", len(d.problems), d.problems[0])
	}
	return out, nil
}
