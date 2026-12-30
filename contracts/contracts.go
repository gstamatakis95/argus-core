// Package contracts embeds the contract of the REST routes, which the operations of agents take their arguments from.
package contracts

import (
	_ "embed"
)

// UI is the OpenAPI document of the REST routes.
//
//go:embed ui-api.openapi.json
var UI []byte
