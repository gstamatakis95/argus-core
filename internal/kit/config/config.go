// Package config is what an operator decides about a process, in one typed value that is read once, at the start. Most
// of it comes from an optional file, argus.yaml, and everything in it has a default. Secrets and the address of the
// database come from the environment. Nothing else in Argus reads either: the value is handed down.
// docs/pages/configuration.html shows the whole file, which a test checks.
package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
)

// File is where the settings are when nobody names another file. It need not exist.
const File = "argus.yaml"

// Config is everything an operator can decide. The zero value is the standard setup without any model.
type Config struct {
	Addr         string      `yaml:"addr"`
	Telemetry    string      `yaml:"telemetry"`
	SearchURL    string      `yaml:"search_url"`
	Files        string      `yaml:"files"`
	Vocabularies string      `yaml:"vocabularies"`
	Prompts      string      `yaml:"prompts"`
	SyncFolders  []string    `yaml:"sync_folders"` // the only folders of this machine that a sync may read
	ReadMemoryMB int         `yaml:"read_memory_mb"`
	NoSample     bool        `yaml:"no_sample"` // a new installation and a new workspace start without the sample
	Settings     Settings    `yaml:"settings"`
	SignIn       SignIn      `yaml:"sign_in"`
	Models       Models      `yaml:"models"`
	Rerank       Rerank      `yaml:"rerank"`
	Automations  Automations `yaml:"automations"`
	OTLP         OTLP        `yaml:"otlp"`
	Streams      []Stream    `yaml:"streams"`

	// SecretsKey seals the secrets of connections. It comes from the environment.
	SecretsKey string `yaml:"-"`
}

// The search URLs that need no operator: OpenSearch as docker-compose.yml starts it, and the memory of the process.
const (
	LocalSearch  = "opensearch+http://localhost:9200"
	MemorySearch = "memory://"
)

// SearchOutside tells whether search documents live outside of the process.
func (c Config) SearchOutside() bool {
	return c.SearchURL != "" && c.SearchURL != MemorySearch
}

// Settings are the defaults of every namespace. A tenant, a namespace and a request can override them.
type Settings struct{ *settingsv1.Settings }

// SignIn says how people come in: with a username and password, unless there are Plugins or it is Open. Owners own the
// workspace default once they sign in with a provider, while nobody else does, and Creators may make workspaces besides
// them: checked e-mail addresses, "@example.org" for a whole domain, or "*".
type SignIn struct {
	Open       bool     `yaml:"open"`    // nobody signs in, and whoever reaches Argus may do everything
	Plugins    []string `yaml:"plugins"` // addresses of identity providers in other processes
	Owners     []string `yaml:"owners"`
	Creators   []string `yaml:"creators"`
	TrustEmail []string `yaml:"trust_email"` // providers whose checked addresses say who a known person is
	PublicURL  string   `yaml:"public_url"`  // where people open Argus and a provider sends them back to
}

// Models says which providers serve model calls and what they may cost.
type Models struct {
	BudgetUSD float64               `yaml:"budget_usd"`
	Routes    map[string][]string   `yaml:"routes"`
	Prices    map[string][2]float64 `yaml:"prices"`
	Providers []Provider            `yaml:"providers"`
	Limits    []Limit               `yaml:"limits"`
}

// Limit is how much may be asked of models in a minute, by everybody together or, with EachWorkspace, by each workspace
// for itself. Without a provider or a model it counts the calls to all of them.
type Limit struct {
	Provider          string `yaml:"provider"`
	Model             string `yaml:"model"`
	RequestsPerMinute int32  `yaml:"requests_per_minute"`
	TokensPerMinute   int32  `yaml:"tokens_per_minute"`
	EachWorkspace     bool   `yaml:"each_workspace"`
}

// Provider is one place that serves model calls.
type Provider struct {
	Name           string            `yaml:"name"`
	Kind           string            `yaml:"kind"`
	URL            string            `yaml:"url"`
	KeyEnv         string            `yaml:"key_env"`
	Bearer         bool              `yaml:"bearer"`
	Models         map[string]string `yaml:"models"`
	EmbedModel     string            `yaml:"embed_model"`
	MaxTokensField string            `yaml:"max_tokens_field"`
	NoEffort       bool              `yaml:"no_effort"`

	// Key is the credential in the variable that KeyEnv names.
	Key string `yaml:"-"`
}

// Rerank is the service that the reranker "service" asks.
type Rerank struct {
	URL    string `yaml:"url"`
	Model  string `yaml:"model"`
	KeyEnv string `yaml:"key_env"`

	// Key is the credential in the variable that KeyEnv names.
	Key string `yaml:"-"`
}

// Automations holds the limits of the rules on graph changes. PrivateHosts lets every address that somebody types in be
// inside the private network: web hooks, MCP servers and Confluence sites.
type Automations struct {
	BudgetUSD    float64 `yaml:"budget_usd"`
	PrivateHosts bool    `yaml:"private_hosts"`
}

// OTLP says where telemetry goes when it is "otlp".
type OTLP struct {
	URL        string            `yaml:"url"`
	HeadersEnv map[string]string `yaml:"headers_env"`
	SkipLog    bool              `yaml:"skip_log"`

	// Headers are the values in the variables that HeadersEnv names.
	Headers map[string]string `yaml:"-"`
}

// Stream is a queue whose messages come in as entries.
type Stream struct {
	Name        string   `yaml:"name"` // part of the reference of every document, the topic when empty
	Kind        string   `yaml:"kind"`
	Brokers     []string `yaml:"brokers"`
	Topic       string   `yaml:"topic"`
	Group       string   `yaml:"group"`
	TLS         bool     `yaml:"tls"`
	SASL        string   `yaml:"sasl"`
	User        string   `yaml:"user"`
	PasswordEnv string   `yaml:"password_env"`
	Map         string   `yaml:"map"` // a jq expression that makes an entry of a message
	Tenant      string   `yaml:"tenant"`
	Namespace   string   `yaml:"namespace"`

	// Password is the credential in the variable that PasswordEnv names.
	Password string `yaml:"-"`
}

// Kafka is the one kind of streams.
const Kafka = "kafka"

// The kinds of providers.
const (
	Anthropic = "anthropic"
	OpenAI    = "openai"
	HTTP      = "http"
	Plugin    = "plugin"
)

// UnmarshalYAML reads the settings under the names that the API uses for them, on top of what is there.
func (s *Settings) UnmarshalYAML(n *yaml.Node) error {
	var v map[string]any
	if err := n.Decode(&v); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	read := &settingsv1.Settings{}
	if err := protojson.Unmarshal(b, read); err != nil {
		return fmt.Errorf("line %d: settings: %w", n.Line, err)
	}
	if s.Settings == nil {
		s.Settings = &settingsv1.Settings{}
	}
	proto.Merge(s.Settings, read)
	return nil
}

// Decode reads a YAML file into v and puts single values on top, each as path=value, such as
// settings.search.reranker=none. A name that v does not have is an error. Without a file name File is read, which may
// be missing.
func Decode(name string, set []string, v any) error {
	b, err := os.ReadFile(cmp.Or(name, File))
	if err != nil && (name != "" || !errors.Is(err, fs.ErrNotExist)) {
		return err
	}
	if err := strict(b, v); err != nil {
		return fmt.Errorf("%s: %w", cmp.Or(name, File), err)
	}
	if err := Put(set, v); err != nil {
		return fmt.Errorf("--set %w", err)
	}
	return nil
}

// Put lays values, each as path=value, over v.
func Put(set []string, v any) error {
	for _, s := range set {
		if err := put(s, v); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// strict decodes YAML and refuses names that v does not have.
func strict(b []byte, v any) error {
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// put decodes path=value into v. The value is YAML, so it can be a list or a map too. Nothing after the = empties a
// text.
func put(s string, v any) error {
	path, text, ok := strings.Cut(s, "=")
	if !ok || path == "" {
		return errors.New("write it as path=value")
	}
	var value any
	if err := yaml.Unmarshal([]byte(text), &value); err != nil {
		return err
	}
	if value == nil {
		value = ""
	}
	for _, name := range slices.Backward(strings.Split(path, ".")) {
		value = map[string]any{name: value}
	}
	b, err := yaml.Marshal(value)
	if err != nil {
		return err
	}
	return strict(b, v)
}

// check fills in what may be left out and refuses what cannot work.
func (c *Config) check() error {
	if c.SignIn.Open && len(c.SignIn.Plugins) > 0 {
		return errors.New("sign_in: open says that nobody signs in, and plugins that they do")
	}
	seen := map[string]bool{}
	for i := range c.Models.Providers {
		p := &c.Models.Providers[i]
		p.Name = cmp.Or(p.Name, p.Kind)
		if err := p.check(seen[p.Name]); err != nil {
			return fmt.Errorf("models.providers: %w", err)
		}
		seen[p.Name] = true
	}
	return c.checkStreams()
}

// checkStreams names the streams that have no name, and refuses what cannot work. Two of one name would take each
// other's entries for their own.
func (c *Config) checkStreams() error {
	seen := map[string]bool{}
	for i := range c.Streams {
		s := &c.Streams[i]
		s.Name = cmp.Or(s.Name, s.Topic)
		switch {
		case s.Kind != Kafka:
			return fmt.Errorf("streams: %q is no kind: use kafka", s.Kind)
		case len(s.Brokers) == 0 || s.Topic == "" || s.Group == "":
			return fmt.Errorf("streams: %s needs brokers, a topic and a group", cmp.Or(s.Name, s.Kind))
		case seen[s.Name]:
			return fmt.Errorf("streams: two are called %q, give one another name", s.Name)
		case (s.SASL == "") != (s.User == ""):
			return fmt.Errorf("streams: %s needs both sasl and user to sign in, or none of them", s.Name)
		}
		seen[s.Name] = true
	}
	return nil
}

// check refuses a provider that cannot work. Taken says that another one has its name.
func (p *Provider) check(taken bool) error {
	switch {
	case !slices.Contains([]string{Anthropic, OpenAI, HTTP, Plugin}, p.Kind):
		return fmt.Errorf("%q is no kind: use anthropic, openai, http or plugin", p.Kind)
	case p.Name != p.Kind && p.Kind != OpenAI && p.Kind != HTTP:
		return fmt.Errorf("%s cannot have a name of its own", p.Kind)
	case taken && p.Kind != Plugin:
		return fmt.Errorf("two are called %q, give one another name", p.Name)
	case (p.Kind == HTTP || p.Kind == Plugin) && p.URL == "":
		return fmt.Errorf("%s needs a url", p.Name)
	}
	return nil
}

// The environment: the one place of Argus that reads variables. Only what must not be in a file is there, which is
// credentials and the address of the database, since it holds a password.

// The variables of Argus. docs/pages/configuration.html lists them, which a test checks.
const (
	databaseURL  = "ARGUS_DATABASE_URL"
	apiToken     = "ARGUS_API_TOKEN"
	secretsKey   = "ARGUS_SECRETS_KEY"
	anthropicKey = "ANTHROPIC_API_KEY"
	openaiKey    = "OPENAI_API_KEY"
)

// keys are the variables that hold the credential of a kind when its provider names no other.
var keys = map[string]string{Anthropic: anthropicKey, OpenAI: openaiKey}

// Secrets are what only the program that serves needs from the environment.
type Secrets struct {
	DatabaseURL string
	APIToken    string
}

// Load reads the file and the environment. Without a name it reads File when there is one. Search is in OpenSearch on
// this machine unless the file says otherwise, or the database is in memory and search with it.
func Load(name string, set []string) (Config, Secrets, error) {
	var c Config
	if err := Decode(name, set, &c); err != nil {
		return c, Secrets{}, err
	}
	s, err := c.Complete()
	if c.SearchURL == "" && s.DatabaseURL != "" && !strings.HasPrefix(s.DatabaseURL, "memory:") {
		c.SearchURL = LocalSearch
	}
	return c, s, err
}

// Complete checks a decoded value and adds what the environment holds: the credentials, and a provider for each key
// that is set when the file has none of that kind.
func (c *Config) Complete() (Secrets, error) {
	if err := c.check(); err != nil {
		return Secrets{}, err
	}
	m := &c.Models
	for _, kind := range []string{Anthropic, OpenAI} {
		listed := slices.ContainsFunc(m.Providers, func(p Provider) bool { return p.Kind == kind || p.Name == kind })
		if !listed && env(keys[kind]) != "" {
			m.Providers = append(m.Providers, Provider{Name: kind, Kind: kind})
		}
	}
	for i := range m.Providers {
		p := &m.Providers[i]
		key, err := credential(p.KeyEnv, "models.providers: "+p.Name)
		if err != nil {
			return Secrets{}, err
		}
		if p.KeyEnv == "" && p.URL == "" {
			key = env(keys[p.Kind])
		}
		p.Key = key
	}
	var err error
	if c.Rerank.Key, err = credential(c.Rerank.KeyEnv, "rerank"); err != nil {
		return Secrets{}, err
	}
	c.OTLP.Headers = map[string]string{}
	for name, variable := range c.OTLP.HeadersEnv {
		if c.OTLP.Headers[name], err = credential(variable, "otlp: "+name); err != nil {
			return Secrets{}, err
		}
	}
	if err := c.passwords(); err != nil {
		return Secrets{}, err
	}
	c.SecretsKey = env(secretsKey)
	return Secrets{DatabaseURL: env(databaseURL), APIToken: env(apiToken)}, nil
}

// passwords reads those of the streams.
func (c *Config) passwords() error {
	for i := range c.Streams {
		s := &c.Streams[i]
		var err error
		if s.Password, err = credential(s.PasswordEnv, "streams: "+s.Name); err != nil {
			return err
		}
	}
	return nil
}

// credential reads the variable that the file names for a credential. One that is not set is an error, since every call
// would fail.
func credential(name, of string) (string, error) {
	if name == "" {
		return "", nil
	}
	if v := env(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s: the variable %s, which holds its key, is not set", of, name)
}

// env reads a variable without the space around it.
func env(name string) string {
	return strings.TrimSpace(os.Getenv(name))
}
