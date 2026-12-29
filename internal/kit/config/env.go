// The environment: the one place of Argus that reads variables. Only what must not be in a file is there, which is
// credentials and the address of the database, since it holds a password.

package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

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
