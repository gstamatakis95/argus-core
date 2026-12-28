// What an operator decides, for a host that reads it together with settings of its own.

package server

import "github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"

// Config is core's part of argus.yaml. The zero value is the standard setup without a model. A host can have it as a
// field of its own file, read that with ReadFile and then call Complete.
type Config = config.Config

// SignIn says how people come in, for a host that decides it in code.
type SignIn = config.SignIn

// Secrets are what the environment holds besides the keys of model providers.
type Secrets = config.Secrets

// ReadFile reads a YAML file into v, argus.yaml when name is empty, and puts the path=value pairs of set on top. A
// name that v does not have is an error.
func ReadFile(name string, set []string, v any) error {
	return config.Decode(name, set, v)
}
