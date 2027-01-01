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
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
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

// The search URLs that need no operator: the database of Argus itself, and the memory of the process. Any other one is
// the address of a Postgres for search alone.
const (
	DatabaseSearch = "database://"
	MemorySearch   = "memory://"
)

// postgresRe matches the address of a Postgres.
var postgresRe = regexp.MustCompile(`^postgres(ql)?://`)

// SearchIn is the Postgres that the search documents live in, given the one with the data. It is empty when they live
// in the memory of the process.
func (c Config) SearchIn(database string) string {
	switch {
	case c.SearchURL == "" || c.SearchURL == MemorySearch:
		return ""
	case c.SearchURL == DatabaseSearch && strings.HasPrefix(database, "memory:"):
		return ""
	case c.SearchURL == DatabaseSearch:
		return database
	}
	return c.SearchURL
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
	BudgetUSD float64             `yaml:"budget_usd"`
	Routes    map[string][]string `yaml:"routes"`
	Providers []Provider          `yaml:"providers"`
	Limits    []Limit             `yaml:"limits"`
}

// Limit is how much each workspace may ask of models in a minute. Without a provider or a model it counts the calls to
// all of them. What a provider or a model takes from everybody together stands where that is registered.
type Limit struct {
	Provider          string `yaml:"provider"`
	Model             string `yaml:"model"`
	RequestsPerMinute int32  `yaml:"requests_per_minute"`
	TokensPerMinute   int32  `yaml:"tokens_per_minute"`
}

// Provider is a registered provider of models, written as in the call PutProvider, with the variable that holds its
// key. There can be any number of one kind.
type Provider struct {
	*gatewayv1.ProviderInfo
	KeyEnv string
	Bearer bool // the kind anthropic sends the key as a bearer token

	// Key is the credential in the variable that KeyEnv names.
	Key string
}

// UnmarshalYAML reads what the API knows of a provider under the names of the API, and the rest beside it.
func (p *Provider) UnmarshalYAML(n *yaml.Node) error {
	var own struct {
		KeyEnv string         `yaml:"key_env"`
		Bearer bool           `yaml:"bearer"`
		Rest   map[string]any `yaml:",inline"`
	}
	if err := n.Decode(&own); err != nil {
		return err
	}
	b, err := json.Marshal(own.Rest)
	if err != nil {
		return err
	}
	*p = Provider{ProviderInfo: &gatewayv1.ProviderInfo{}, KeyEnv: own.KeyEnv, Bearer: own.Bearer}
	if err := protojson.Unmarshal(b, p.ProviderInfo); err != nil {
		return fmt.Errorf("line %d: models.providers: %w", n.Line, err)
	}
	return nil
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
	Anthropic  = "anthropic"
	OpenAI     = "openai"
	OpenRouter = "openrouter"
	HTTP       = "http"
	Plugin     = "plugin"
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
	switch u := c.SearchURL; {
	case u == "" || u == DatabaseSearch || u == MemorySearch || postgresRe.MatchString(u):
	case strings.HasPrefix(u, "opensearch"):
		return errors.New("search_url names an OpenSearch, which Argus does not use any more. Take the setting away, " +
			"and search is in the database. The changelog has the steps")
	default:
		return errors.New("search_url is database://, memory:// or the address of a Postgres (postgres://...)")
	}
	seen := map[string]bool{}
	for i := range c.Models.Providers {
		p := &c.Models.Providers[i]
		if p.ProviderInfo == nil {
			p.ProviderInfo = &gatewayv1.ProviderInfo{}
		}
		p.Name = cmp.Or(p.Name, p.Kind)
		if seen[p.Name] {
			return fmt.Errorf("models.providers: two are called %q, give one another name", p.Name)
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

// Load reads the file and the environment. Without a name it reads File when there is one. Search is in the
// database unless the file says otherwise, or the database is in memory and search with it.
func Load(name string, set []string) (Config, Secrets, error) {
	var c Config
	if err := Decode(name, set, &c); err != nil {
		return c, Secrets{}, err
	}
	s, err := c.Complete()
	if c.SearchURL == "" && s.DatabaseURL != "" && !strings.HasPrefix(s.DatabaseURL, "memory:") {
		c.SearchURL = DatabaseSearch
	}
	return c, s, err
}

// Complete checks a decoded value and adds what the environment holds: the credentials, and Anthropic with all of its
// models when the variable of its key is set and the file registers no provider of that kind.
func (c *Config) Complete() (Secrets, error) {
	if err := c.check(); err != nil {
		return Secrets{}, err
	}
	m := &c.Models
	listed := slices.ContainsFunc(m.Providers, func(p Provider) bool {
		return p.Kind == Anthropic || p.Name == Anthropic
	})
	if !listed && env(anthropicKey) != "" {
		m.Providers = append(m.Providers, Provider{ProviderInfo: &gatewayv1.ProviderInfo{Name: Anthropic,
			Kind: Anthropic}})
	}
	for i := range m.Providers {
		p := &m.Providers[i]
		key, err := credential(p.KeyEnv, "models.providers: "+p.Name)
		if err != nil {
			return Secrets{}, err
		}
		if p.KeyEnv == "" && p.Url == "" {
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
