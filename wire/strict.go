package wire

import "github.com/oversire/cli/internal/core/app"

// Decode decodes data into v and fails on fields that the contract does not know.
var Decode = app.Decode
