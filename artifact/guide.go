package artifact

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
)

//go:embed guide/*.md
var guideFS embed.FS

// guideTopics are the topics of the craft guide, in the order of the read.
//
//nolint:gochecknoglobals // static table, never mutated
var guideTopics = []string{"design", "canvas", "page", "doc", "system"}

// errUnknownTopic names a topic that the guide does not hold.
var errUnknownTopic = errors.New("unknown topic")

// Topics gives the topics of the guide, in the order of the read.
func Topics() []string { return slices.Clone(guideTopics) }

// Guide gives the text of a topic of the guide. "all" gives each topic in the order of Topics, with a rule between
// two topics. An unknown topic gives an error that wraps errUnknownTopic and lists the topics.
func Guide(topic string) (string, error) {
	if topic == "all" {
		var out strings.Builder
		for i, t := range guideTopics {
			if i > 0 {
				out.WriteString("\n---\n\n")
			}
			text, err := Guide(t)
			if err != nil {
				return "", err
			}
			out.WriteString(text)
		}
		return out.String(), nil
	}
	if !slices.Contains(guideTopics, topic) {
		return "", fmt.Errorf("%w %q: use %s or all", errUnknownTopic, topic, strings.Join(guideTopics, ", "))
	}
	b, err := guideFS.ReadFile("guide/" + topic + ".md")
	if err != nil {
		return "", err
	}
	return string(b), nil
}
