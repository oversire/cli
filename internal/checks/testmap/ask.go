package testmap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
)

// promptBudget is the most outline characters that go into one prompt.
const promptBudget = 12_000

// reply is the shape of the answer of the prompt testMap. The current map goes into the prompt in the same shape,
// with its keys in order.
type reply struct {
	Suites []replySuite `json:"suites"`
	Notes  []string     `json:"notes,omitempty"`
}

type replySuite struct {
	Command []string    `json:"command,omitempty"`
	Kind    string      `json:"kind,omitempty"`
	Root    string      `json:"root,omitempty"`
	Rules   []replyRule `json:"rules,omitempty"`
	Units   []replyUnit `json:"units,omitempty"`
}

type replyRule struct {
	Glob   string   `json:"glob"`
	Note   string   `json:"note,omitempty"`
	Target string   `json:"target"`
	Units  []string `json:"units,omitempty"`
}

type replyUnit struct {
	Args  []string `json:"args,omitempty"`
	Globs []string `json:"globs"`
	Name  string   `json:"name"`
}

// AskInput gives the input of the AI task testMap. mode is "draft" or "check".
func AskInput(o checks.TestMapOutline, current []checks.TestMapSuite, graphs []checks.TestGraph, suspects []checks.TestSuspect, mode string) ai.AIInput {
	ctx := map[string]string{"mode": mode, "ciCommands": strings.Join(o.CICommands, "\n")}
	if len(current) > 0 {
		suites := make([]replySuite, len(current))
		for i, s := range current {
			suites[i] = replySuite{Command: s.Command, Kind: string(s.Kind), Root: s.Root}
			for _, u := range s.Units {
				suites[i].Units = append(suites[i].Units, replyUnit{Args: u.Args, Globs: u.Globs, Name: u.Name})
			}
			for _, r := range s.Rules {
				suites[i].Rules = append(suites[i].Rules, replyRule{Glob: r.Glob, Note: r.Note, Target: string(r.Target), Units: r.Units})
			}
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(suites) // strings only
		ctx["current"] = strings.TrimSpace(b.String())
	}
	var lines []string
	for _, g := range graphs {
		lines = append(lines, fmt.Sprintf("Suite %s (%s):", g.Suite, g.Kind))
		for _, u := range g.Units {
			reads := make([]string, len(u.Reads))
			for i, read := range u.Reads {
				reads[i] = read.Path
				if read.Deep {
					reads[i] = strings.TrimSuffix(read.Path, "/") + "/**"
				}
			}
			lines = append(lines, "- "+u.Name+": "+strings.Join(reads, ", "))
		}
	}
	ctx["graphs"] = strings.Join(lines, "\n")
	lines = nil
	for _, s := range suspects {
		lines = append(lines, fmt.Sprintf("- %s %s failed in run %s on %s", s.Suite, s.Unit, s.Run, s.At.UTC().Format("2006-01-02")))
	}
	ctx["suspects"] = strings.Join(lines, "\n")
	return ai.AIInput{Text: outlineText(o, promptBudget), Context: ctx}
}

// outlineText gives the paths that fit the budget. A cut outline ends with the file count of each folder.
func outlineText(o checks.TestMapOutline, budget int) string {
	size := utf8.RuneCountInString
	all := strings.Join(o.Paths, "\n")
	if size(all) <= budget && !o.Truncated {
		return all
	}
	tail := "\nMore files in these folders (folder: files):"
	for _, d := range o.Dirs {
		if size(tail)+size(d.Dir)+12 <= budget/4 {
			tail += fmt.Sprintf("\n%s: %d", d.Dir, d.Files)
		}
	}
	out, shown := "", 0
	for _, p := range o.Paths {
		if size(out)+size(p)+1+size(tail) > budget {
			break
		}
		if out != "" {
			out += "\n"
		}
		out += p
		shown++
	}
	if hidden := len(o.Paths) - shown; hidden > 0 {
		return out + fmt.Sprintf("\n(%d more paths are not shown.)", hidden) + tail
	}
	return out + "\n(The list of paths is cut.)" + tail
}

//nolint:gochecknoglobals // a list that no one writes
var suiteKinds = []checks.TestMapKind{checks.TestMapSwiftPM, checks.TestMapGo, checks.TestMapXcode, checks.TestMapNode,
	checks.TestMapCargo, checks.TestMapAI, checks.TestMapManual}

// ParseSuites reads the suites of an AI reply. It refuses suites that a map cannot hold.
func ParseSuites(text string, graphs []checks.TestGraph) ([]checks.TestMapSuite, []string, error) {
	raw, ok := ai.Object(text)
	if !ok {
		return nil, nil, errors.New("The reply is not a JSON object.") //nolint:staticcheck // a person reads the text
	}
	var in reply
	if json.Unmarshal(raw, &in) != nil {
		return nil, nil, errors.New("The reply does not have the shape of a test map.") //nolint:staticcheck // a person reads the text
	}
	if len(in.Suites) == 0 {
		return nil, nil, errors.New("The reply has no suites.") //nolint:staticcheck // a person reads the text
	}
	var suites []checks.TestMapSuite
	for _, s := range in.Suites {
		kind, root := checks.TestMapKind(s.Kind), s.Root
		if kind == "" {
			kind = checks.TestMapAI
		}
		if !slices.Contains(suiteKinds, kind) {
			return nil, nil, fmt.Errorf("Unknown suite kind %s.", kind) //nolint:staticcheck // a person reads the text
		}
		if root == "" {
			root = "."
		}
		suite := checks.TestMapSuite{ID: string(kind) + ":" + root, Kind: kind, Root: root, Command: s.Command}
		for _, u := range s.Units {
			suite.Units = append(suite.Units, checks.TestMapUnit{Name: u.Name, Globs: u.Globs, Args: u.Args})
		}
		for _, r := range s.Rules {
			rule := checks.TestMapRule{Glob: r.Glob, Target: checks.TestMapTarget(r.Target), Source: checks.SourceAI, Note: r.Note}
			if rule.Target == checks.TargetUnits {
				rule.Units = r.Units
			}
			suite.Rules = append(suite.Rules, rule)
		}
		suites = append(suites, suite)
	}
	if err := Check(checks.TestMap{State: checks.TestMapActive, Suites: suites}, graphs...); err != nil {
		return nil, nil, err
	}
	return suites, slices.DeleteFunc(in.Notes, func(n string) bool { return n == "" }), nil
}
