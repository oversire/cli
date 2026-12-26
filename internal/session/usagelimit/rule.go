// Package usagelimit reads the reset time of a provider usage limit from the error text of a session.
package usagelimit

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
)

// Error is the error of a hook call that stopped a session.
type Error struct {
	Provider string
	Type     string
	Message  string
	Body     string
	Status   int
}

// Code reads error.code of Body as JSON. It gives "" for a bad body.
func (e Error) Code() string {
	var doc struct {
		Error struct {
			Code json.RawMessage `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(e.Body), &doc) != nil || len(doc.Error.Code) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(doc.Error.Code, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(doc.Error.Code, &n) == nil {
		return n.String()
	}
	return ""
}

// Rule reads the reset time of one vendor error code.
type Rule struct {
	Providers []string       // provider id prefixes
	Code      string         // the vendor error code
	Pattern   *regexp.Regexp // group 1 is the time text
	Layout    string         // the time layout
	Zone      *time.Location // the zone of the time text
}

// Match tells if the rule reads e. It gives the reset time, or a zero time when the code matches and the text has no time.
func (r Rule) Match(e Error) (time.Time, bool) {
	if e.Code() != r.Code {
		return time.Time{}, false
	}
	if e.Provider != "" && !slices.ContainsFunc(r.Providers, func(p string) bool { return strings.HasPrefix(e.Provider, p) }) {
		return time.Time{}, false
	}
	text := ""
	for _, src := range []string{e.Message, e.Body} {
		if m := r.Pattern.FindStringSubmatch(src); len(m) > 1 {
			text = m[1]
			break
		}
	}
	if text == "" {
		return time.Time{}, true
	}
	t, err := time.ParseInLocation(r.Layout, text, r.Zone)
	if err != nil {
		return time.Time{}, true
	}
	return t, true
}

// Table is a list of provider rules, in the order of the check.
type Table []Rule

// Rules is the provider table. China has no daylight saving time, so a fixed +08:00 is safe.
var Rules = Table{{ //nolint:gochecknoglobals // a table that no one writes
	Providers: []string{"zai", "zhipuai"},
	Code:      "1308",
	Pattern:   regexp.MustCompile(`reset at (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})`),
	Layout:    time.DateTime,
	Zone:      time.FixedZone("UTC+8", 8*3600),
}}

// Found is the limit that a hook error gives.
type Found struct {
	Limit bool
	// The facts of the limit. ResetsAt is zero when the reset time is not known.
	Provider, Code, Message string
	ResetsAt                time.Time
}

// MaxMessage is the longest message that Found keeps, in runes.
const MaxMessage = 300

// Find checks e with the rules. A quota error with no rule match is a limit with an unknown reset time.
func (t Table) Find(e Error) Found {
	f := Found{Provider: e.Provider, Code: e.Code(), Message: app.Clip(e.Message, MaxMessage)}
	for _, r := range t {
		if at, ok := r.Match(e); ok {
			f.Limit, f.ResetsAt = true, at
			return f
		}
	}
	if e.Type == "provider.quota" {
		f.Limit = true
	}
	return f
}
