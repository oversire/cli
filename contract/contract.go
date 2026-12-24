// Package contract holds the files of the wire contract that the daemon reads at run time.
package contract

import "embed"

// Prompts holds the prompt templates of the AI tasks, as prompts/<kind>.md.
//
//go:embed prompts/*.md
var Prompts embed.FS
