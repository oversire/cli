package artifact

import (
	"strings"

	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/internal/core/event"
)

// human is a person who writes a comment from the CLI.
var human = event.Actor{Type: event.ActorHuman, Name: "you", Via: "cli"}

func commentIDs(list []artifacts.Comment) string {
	ids := make([]string, len(list))
	for i, com := range list {
		ids[i] = com.ID
	}
	return strings.Join(ids, " ")
}
