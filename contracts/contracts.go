// Package contracts embeds the contract of the routes for files,
// which the operations of agents take their arguments from.
package contracts

import (
	_ "embed"
)

// UI is the OpenAPI document of the routes for files.
//
//go:embed ui-api.openapi.json
var UI []byte
