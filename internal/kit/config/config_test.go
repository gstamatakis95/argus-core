// Tests of argus.yaml and the environment: what is read, what is refused, and that the guide shows all of it.

package config

import (
	"html"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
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

// topic is the start of a stream that works.
const topic = "{kind: kafka, brokers: [b], topic: t, group: g"

// TestRefused names what is wrong with a file instead of going on without it.
func TestRefused(t *testing.T) {
	clear(t)
	for text, says := range map[string]string{
		"serch: {}":                          "serch",
		"settings: {search: {rerank: none}}": "rerank",
		"models: {providers: [{kind: openai, modles: []}]}":             "modles",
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

// TestKeys adds Anthropic when its key is set and nobody registered it. Each of several accounts gets its own key, and
// none is sent to another address by accident.
func TestKeys(t *testing.T) {
	clear(t)
	c, _, err := Load("", nil)
	if err != nil || len(c.Models.Providers) != 0 {
		t.Fatalf("without a key: %+v %v", c.Models, err)
	}
	t.Setenv(anthropicKey, "k")
	t.Setenv("OTHER_KEY", "k2")
	if c, _, err = Load("", nil); err != nil || len(c.Models.Providers) != 1 || c.Models.Providers[0].Key != "k" {
		t.Fatalf("with a key: %+v %v", c.Models, err)
	}
	c, _, err = Load(write(t, `models: {providers: [{kind: anthropic, url: "http://localhost:1"}, {name: usual,
		kind: anthropic}, {name: other, kind: anthropic, key_env: OTHER_KEY, models: [{id: m, effort: low}]}]}`), nil)
	if err != nil || len(c.Models.Providers) != 3 {
		t.Fatalf("several of one kind: %+v %v", c.Models, err)
	}
	for i, want := range []string{"", "k", "k2"} {
		if p := c.Models.Providers[i]; p.Key != want {
			t.Errorf("%s has the key %q, want %q", p.Name, p.Key, want)
		}
	}
	if m := c.Models.Providers[2].Models[0]; m.Id != "m" || m.Effort != "low" {
		t.Errorf("the model of the third: %v", m)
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
	all := append(names(reflect.TypeFor[Config]()), "key_env", "bearer")
	for _, m := range []proto.Message{&gatewayv1.ProviderInfo{}, &gatewayv1.Model{}} {
		fields := m.ProtoReflect().Descriptor().Fields()
		for i := range fields.Len() {
			all = append(all, string(fields.Get(i).Name()))
		}
	}
	told := []string{"capabilities", "version", "own", "has_key", "changed_by", "changed_at"}
	for _, name := range all {
		if slices.Contains(told, name) {
			continue
		}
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
