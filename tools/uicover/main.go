// Command uicover says which controls of the workbench no browser suite uses. A control is a handler, a key or a link
// in workbench/app/js. The suites run against a copy of the workbench in which each control reports when it is used.
//
//	uicover -copy DIR -hits FILE -addr HOST:PORT   writes the copy, then notes what is used until it is stopped
//	uicover -hits FILE                             lists the controls that nothing used, exits 1 when there are any
//
// tools/ui-suites.sh runs both.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// app is where the workbench is, seen from the root of the repository.
const app = "workbench/app"

// main writes the copy and listens, or reports.
func main() {
	dir := flag.String("copy", "", "write the reporting copy of the workbench into this folder, and listen")
	hits := flag.String("hits", "", "the file of what was used")
	addr := flag.String("addr", "127.0.0.1:8789", "where the copy reports to")
	flag.Parse()
	if *dir != "" {
		log.Fatal(listen(*dir, *hits, *addr))
	}
	used, err := os.ReadFile(*hits)
	if err != nil {
		log.Fatal(err)
	}
	all, err := controls(app)
	if err != nil {
		log.Fatal(err)
	}
	if left := unused(all, string(used)); report(os.Stdout, all, left) {
		os.Exit(1)
	}
}

// listen writes the copy and then adds a line to the file of hits for each control that is used.
func listen(dir, hits, addr string) error {
	at, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if err := write(app, dir, "http://"+addr); err != nil {
		return err
	}
	out, err := os.Create(hits)
	if err != nil {
		return err
	}
	var mu sync.Mutex
	note := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := io.ReadAll(io.LimitReader(r.Body, 200))
		mu.Lock()
		defer mu.Unlock()
		if _, err := fmt.Fprintln(out, string(id)); err != nil {
			log.Print(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return (&http.Server{Handler: note, ReadHeaderTimeout: time.Minute}).Serve(at)
}

// controls lists every control of the workbench.
func controls(app string) ([]control, error) {
	files, err := filepath.Glob(filepath.Join(app, "js", "*.js"))
	var out []control
	for _, path := range files {
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, scan(filepath.Base(path), string(text))...)
	}
	return out, err
}

// id names a control in the copy and in the file of hits.
func (c control) id() string { return fmt.Sprintf("%s:%d:%d", c.file, c.line, c.from) }

// unused lists the controls that the file of hits does not name.
func unused(all []control, hits string) []control {
	used := strings.Split(hits, "\n")
	return slices.DeleteFunc(slices.Clone(all), func(c control) bool { return slices.Contains(used, c.id()) })
}

// report writes the unused controls with their place. It says whether there are any.
func report(w io.Writer, all, left []control) bool {
	for _, c := range left {
		_, _ = fmt.Fprintf(w, "%s/js/%s:%d: no browser suite uses this %s: %s\n", app, c.file, c.line, c.what, c.code)
	}
	_, _ = fmt.Fprintf(w, "controls: the browser suites use %d of %d\n", len(all)-len(left), len(all))
	return len(left) > 0
}
