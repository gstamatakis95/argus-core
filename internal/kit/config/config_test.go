// Tests of argus.yaml and the environment: what is read, what is refused, and that the guide shows all of it.

package config

import (
	"html"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// write makes a file and returns its name.
func write(t *testing.T, text string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), File)
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// clear empties the variables that Argus reads, whatever the machine has set.
func clear(t *testing.T) {
	t.Helper()
	for _, k := range []string{databaseURL, apiToken, secretsKey, anthropicKey, openaiKey} {
		t.Setenv(k, "")
	}
}

// TestLoad reads a file, single values on top of it, and the secrets.
func TestLoad(t *testing.T) {
	clear(t)
	t.Setenv(databaseURL, "memory://")
	t.Setenv("ROUTER_KEY", " secret ")
	t.Setenv("OTLP_KEY", "sent along")
	name := write(t, `
telemetry: log
otlp: {headers_env: {x-key: OTLP_KEY}}
settings:
  search: {reranker: none, limit: 5}
  algorithms:
    resolution: {name: weighted, params: {merge_name: 0.95}}
models:
  routes: {generate: [router, anthropic]}
  prices: {some.model-1.5: [1, 2]}
  limits: [{provider: router, model: small, requests_per_minute: 20, each_workspace: true}]
  providers:
    - {name: router, kind: openai, url: "https://router.example/v1", key_env: ROUTER_KEY}
`)
	c, s, err := Load(name, []string{"settings.search.reranker=words", "models.budget_usd=3", "telemetry=",
		"settings.llm.models.steps.extract={model: small, effort: low}"})
	if err != nil {
		t.Fatal(err)
	}
	st := c.Settings
	if c.Telemetry != "" {
		t.Errorf("nothing after the = left %q", c.Telemetry)
	}
	if s.DatabaseURL != "memory://" || st.GetSearch().GetReranker() != "words" || st.GetSearch().GetLimit() != 5 {
		t.Errorf("read %v %v", s, st)
	}
	if st.GetAlgorithms()["resolution"].GetParams().AsMap()["merge_name"] != 0.95 ||
		st.GetLlm().GetModels().GetSteps()["extract"].GetModel() != "small" {
		t.Errorf("read %v", st)
	}
	if c.OTLP.Headers["x-key"] != "sent along" {
		t.Errorf("read the headers %v", c.OTLP.Headers)
	}
	checkModels(t, c.Models)
}

// checkModels checks the models that TestLoad read.
func checkModels(t *testing.T, m Models) {
	t.Helper()
	if m.BudgetUSD != 3 || m.Prices["some.model-1.5"] != [2]float64{1, 2} || len(m.Providers) != 1 ||
		m.Providers[0].Key != "secret" || len(m.Limits) != 1 || m.Limits[0].RequestsPerMinute != 20 {
		t.Errorf("read %+v", m)
	}
}

// topic is the start of a stream that works.
const topic = "{kind: kafka, brokers: [b], topic: t, group: g"

// TestRefused names what is wrong with a file instead of going on without it.
func TestRefused(t *testing.T) {
	clear(t)
	for text, says := range map[string]string{
		"serch: {}":                                                     "serch",
		"settings: {search: {rerank: none}}":                            "rerank",
		"models: {providers: [{kind: gpt}]}":                            "is no kind",
		"models: {providers: [{kind: http}]}":                           "needs a url",
		"models: {providers: [{kind: anthropic, name: x}]}":             "name of its own",
		"models: {providers: [{kind: openai}, {kind: openai}]}":         "two are called",
		"models: {providers: [{kind: openai, key_env: ARGUS_NOT_SET}]}": "ARGUS_NOT_SET",
		"otlp: {headers_env: {x-key: ARGUS_NOT_SET}}":                   "ARGUS_NOT_SET",
		"streams: [{kind: pigeon}]":                                     "is no kind",
		"streams: [{kind: kafka, topic: t, brokers: [b]}]":              "a group",
		"streams: [" + topic + "}, " + topic + "}]":                     "two are called",
		"streams: [" + topic + ", user: ann}]":                          "both sasl and user",
		"streams: [" + topic + ", password_env: ARGUS_NOT_SET}]":        "ARGUS_NOT_SET",
	} {
		if _, _, err := Load(write(t, text), nil); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v, want %q", text, err, says)
		}
	}
	if _, _, err := Load("no-such-file.yaml", nil); err == nil {
		t.Error("a file that was asked for and is missing was ignored")
	}
	for _, set := range []string{"addr", "adr=:80", "settings.search.limit=many"} {
		if _, _, err := Load("", []string{set}); err == nil {
			t.Errorf("--set %s was accepted", set)
		}
	}
}

// TestKeys adds a provider for each key that is set, and never sends such a key to another address.
func TestKeys(t *testing.T) {
	clear(t)
	c, _, err := Load("", nil)
	if err != nil || len(c.Models.Providers) != 0 {
		t.Fatalf("without a key: %+v %v", c.Models, err)
	}
	t.Setenv(openaiKey, "k")
	if c, _, err = Load("", nil); err != nil || len(c.Models.Providers) != 1 || c.Models.Providers[0].Key != "k" {
		t.Fatalf("with a key: %+v %v", c.Models, err)
	}
	c, _, err = Load(write(t, `models: {providers: [{kind: openai, url: "http://localhost:1"}]}`), nil)
	if err != nil || len(c.Models.Providers) != 1 || c.Models.Providers[0].Key != "" {
		t.Fatalf("with an address: %+v %v", c.Models, err)
	}
}

// TestSearch checks where search is when the file does not say, and that the file wins.
func TestSearch(t *testing.T) {
	clear(t)
	for _, c := range []struct{ db, set, want string }{
		{"postgres://localhost/argus", "", LocalSearch},
		{"postgres://localhost/argus", MemorySearch, MemorySearch},
		{"memory://", "", ""},
		{"memory://", LocalSearch, LocalSearch},
	} {
		t.Setenv(databaseURL, c.db)
		got, _, err := Load("", []string{"search_url=" + c.set})
		if err != nil || got.SearchURL != c.want {
			t.Errorf("%s with %q: %q %v, want %q", c.db, c.set, got.SearchURL, err, c.want)
		}
	}
}

// guide reads docs/pages/configuration.html.
func guide(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "pages", "configuration.html"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestTheGuideShowsTheWholeFile reads the example of the guide, which has to name every value there is.
func TestTheGuideShowsTheWholeFile(t *testing.T) {
	doc := guide(t)
	_, rest, _ := strings.Cut(doc, `<code class="language-yaml">`)
	example, _, ok := strings.Cut(rest, "</code>")
	if !ok {
		t.Fatal("the guide shows no file")
	}
	var c Config
	if err := Decode(write(t, html.UnescapeString(example)), nil, &c); err != nil {
		t.Fatal(err)
	}
	if err := c.check(); err != nil {
		t.Error(err)
	}
	for _, name := range names(reflect.TypeFor[Config]()) {
		if !regexp.MustCompile(`(?m)\b` + name + `:`).MatchString(example) {
			t.Errorf("the example does not show %s", name)
		}
	}
	for _, v := range []string{databaseURL, apiToken, secretsKey, anthropicKey, openaiKey} {
		if !strings.Contains(doc, "<td><code>"+v+"</code></td>") {
			t.Errorf("the guide does not list %s", v)
		}
	}
}

// names lists the names of the values of a struct and of the structs in it.
func names(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "-" || tag == "" {
			continue
		}
		out = append(out, tag)
		in := f.Type
		if in.Kind() == reflect.Slice {
			in = in.Elem()
		}
		if in.Kind() == reflect.Struct && in != reflect.TypeFor[Settings]() {
			out = append(out, names(in)...)
		}
	}
	return out
}

// TestOnlyThisPackageReadsTheEnvironment keeps variables from spreading again: a setting belongs into Config.
func TestOnlyThisPackageReadsTheEnvironment(t *testing.T) {
	reads := regexp.MustCompile(`os\.(Getenv|LookupEnv|Environ|ExpandEnv)\(`)
	root := filepath.Join("..", "..", "..")
	for _, dir := range []string{"cmd", "internal", "ports", "server", "workbench"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d os.DirEntry, err error) error {
			test := strings.HasSuffix(p, "_test.go") || strings.Contains(p, "test"+string(os.PathSeparator))
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || test ||
				strings.HasSuffix(p, filepath.Join("kit", "config", "config.go")) {
				return err
			}
			src, err := os.ReadFile(p)
			if reads.Match(src) {
				t.Errorf("%s reads the environment. Add a field to config.Config and hand it down", p)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
