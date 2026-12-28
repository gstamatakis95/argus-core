// Running suites: one database, one store of model answers, every suite at the same time.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/replay"
	_ "github.com/gstamatakis95/argus-knowledge-base/internal/adapters" // the databases a URL can name
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// errWorse is a run in which a gate newly fails, a score got worse or a suite broke. The report says which.
var errWorse = errors.New("worse than the committed results")

// scratchURL is the database URL with settings that suit scratch tables: commits do not wait for the disk, and each
// domain has enough connections for suites that run at the same time. Other databases need nothing.
func scratchURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(u.Scheme, "postgres") {
		return s, nil
	}
	q := u.Query()
	for k, v := range map[string]string{"synchronous_commit": "off", "pool_max_conns": "16"} {
		if !q.Has(k) {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// openAnswers opens the kept answers over the model that argus.yaml configures, and puts the settings of that file
// under the whole run.
func openAnswers(ctx context.Context, o *options) (*replay.Store, error) {
	c, _, err := config.Load(o.config, o.set)
	if err != nil {
		return nil, err
	}
	if err := kset.CheckDeployment(c.Settings.Settings); err != nil {
		return nil, err
	}
	d, err := llmgateway.Build(ctx, llmgateway.Options{Models: c.Models})
	if err != nil {
		return nil, err
	}
	kset.Install(&kset.Resolver{Deployment: c.Settings.Settings})
	kset.InstallLLM(d.Gateway.Serves)
	return replay.Open(o.answers, o.pace.Over(d.Gateway), o.budget)
}

// backendOf makes what reads the documents of one suite: the reader the environment chooses, else the one of the flags.
func backendOf(ctx context.Context, o *options, env *pipeline.Env, st *replay.Store) (pipeline.BackendFactory, error) {
	if st == nil || env.Algorithms["reader"].Name == "heuristic" {
		return evals.Rules, nil
	}
	ctx, err := env.Choose(ctx)
	if err != nil {
		return nil, err
	}
	m, err := evals.ModelBackend(ctx, st.Session(), o.budget)
	if err != nil {
		return nil, err
	}
	return func() extraction.Backend { return m.Again("") }, nil
}

// commit is the version a run was made on, with a plus when files differ from it.
func commit(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "git", "describe", "--always", "--dirty=+", "--exclude=*").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// run runs suites at the same time, prints the report and fails when something got worse.
func run(ctx context.Context, o *options, picked []*suite, out, progress io.Writer) error {
	u, err := scratchURL(o.db)
	if err != nil {
		return err
	}
	var st *replay.Store
	if o.model {
		if st, err = openAnswers(ctx, o); err != nil {
			return err
		}
	}
	if len(o.algos) > 0 {
		return contest(ctx, o, picked, st, u, out, progress)
	}
	env, err := pipeline.OpenEnv(ctx, u)
	if err != nil {
		return fmt.Errorf("%w (`make db` starts a Postgres)", err)
	}
	defer env.Close()
	r := scoreAll(ctx, o, picked, env, st, progress)
	if st != nil {
		used, hits := st.Used()
		r.CostUSD, r.Replayed = used.CostUSD, hits
	}
	r.print(out, o.all)
	if err := errors.Join(r.keep(o.out), r.log(o.out)); err != nil {
		return err
	}
	if o.save {
		return saveBaselines(o, picked, r, out)
	}
	if !r.OK {
		return errWorse
	}
	return nil
}

// scoreAll runs suites at the same time in one environment.
func scoreAll(ctx context.Context, o *options, picked []*suite, env *pipeline.Env, st *replay.Store,
	progress io.Writer,
) *record {
	t0 := time.Now()
	r := &record{At: t0.UTC(), Commit: commit(ctx), Note: o.note, Reader: o.reader(), Quick: o.quick, OK: true,
		Algorithms: label(env.Algorithms), Suites: make([]*outcome, len(picked))}
	var wg sync.WaitGroup
	for i, s := range picked {
		wg.Go(func() { r.Suites[i] = runOne(ctx, o, s, env, st, progress) })
	}
	wg.Wait()
	for _, x := range r.Suites {
		r.OK = r.OK && x.OK
	}
	r.Seconds = time.Since(t0).Seconds()
	return r
}

// runOne runs one suite and compares it with its baseline.
func runOne(ctx context.Context, o *options, s *suite, env *pipeline.Env, st *replay.Store,
	progress io.Writer,
) *outcome {
	t0 := time.Now()
	x := &outcome{Suite: s.name}
	log := func(string) {}
	if o.verbose {
		log = func(l string) { _, _ = fmt.Fprintf(progress, "[%6.1fs] %s: %s\n", time.Since(t0).Seconds(), s.name, l) }
	}
	be, err := backendOf(ctx, o, env, st)
	if err == nil {
		var res M
		j := &job{opt: o, env: env, backend: be, log: log}
		if st != nil {
			j.gen = st.Session()
			j.view = func() port.Generator { return st.Session() }
		}
		if res, err = s.run(ctx, j); err == nil {
			x.raw, err = evals.Plain(res)
		}
	}
	x.Seconds = time.Since(t0).Seconds()
	if err != nil {
		x.Error = err.Error()
		return x
	}
	if x.Scores = scoresOf(x.raw); len(x.Scores) == 0 {
		x.Error = "nothing was measured: the result has no gate and no headline number"
		return x
	}
	base, had, err := committed(filepath.Join(o.results, s.baseline(o)))
	if err != nil {
		x.Error = err.Error()
		return x
	}
	if had {
		x.Baseline = s.baseline(o)
	} else {
		x.Scores = floored(x.Scores)
	}
	x.Scores, x.OK = compare(x.Scores, base)
	return x
}

// committed reads the scores of a committed result, and tells whether there is one. A file that is there and cannot be
// read is an error: without it nothing would be compared.
func committed(file string) ([]score, bool, error) {
	b, err := evals.Load(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("the committed result %s cannot be read, restore or delete it: %w", file, err)
	}
	return scoresOf(b), true, nil
}

// saveBaselines makes a run's results the committed ones. A quick or a failed suite has no full result to commit.
func saveBaselines(o *options, picked []*suite, r *record, out io.Writer) error {
	if o.quick {
		return errors.New("--save needs a full run, without --quick")
	}
	for i, s := range picked {
		x := r.Suites[i]
		if x.Error != "" {
			return fmt.Errorf("%s did not finish, nothing saved for it: %s", s.name, x.Error)
		}
		raw := x.raw
		if s.public {
			raw = public.Slim(raw, 12).(M)
		}
		file := filepath.Join(o.results, s.baseline(o))
		if err := writeJSON(file, raw); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "saved", file)
	}
	return nil
}

// audit has the judge model read a sample of a public run's false positives and of its cited evidence.
func audit(ctx context.Context, o *options, files []string, out io.Writer) error {
	if len(files) != 1 {
		return errUsage
	}
	if _, err := os.Stat(files[0]); err != nil {
		return err
	}
	st, err := openAnswers(ctx, o)
	if err != nil {
		return err
	}
	judge, err := evals.ModelBackend(ctx, st.Session(), o.budget)
	if err != nil {
		return err
	}
	n := o.n
	if n == 0 {
		n = 25
	}
	res, file, err := public.Audit(ctx, files[0], judge, n, 13, filepath.Join(o.out, "audit"),
		filepath.Join(o.out, "audit-full"))
	if err != nil {
		return err
	}
	fp, ev := res["false_positives"].(M), res["evidence"].(M)
	used, _ := st.Used()
	_, _ = fmt.Fprintf(out, "false positives the source supports: %v of %v\n"+
		"facts their cited evidence supports: %v of %v\n"+
		"$%.2f spent, verdicts in %s\n", fp["supported_by_source"], fp["judged"], ev["entailed_by_cited_evidence"],
		ev["judged"], used.CostUSD, file)
	return nil
}
