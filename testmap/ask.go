package testmap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// promptBudget is the most outline characters that go into one prompt.
const promptBudget = 12_000

// ask makes an AI draft, or a check, of the map of a repo and keeps it as the proposal. It ports TestMapPrompts of
// the app.
func (rt *Routes) ask(w http.ResponseWriter, r *http.Request) {
	if rt.AI == nil {
		server.WriteError(w, http.StatusNotImplemented, "This daemon has no AI engine.")
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "draft"
	}
	if mode != "draft" && mode != "check" {
		server.WriteError(w, http.StatusBadRequest, `The mode is "draft" or "check".`)
		return
	}
	repo, dir, ok := rt.checkout(w, r)
	if !ok {
		return
	}
	outline, err := Outline(r.Context(), rt.git, dir, outlineLimit)
	if err != nil {
		server.Fail(w, err)
		return
	}
	current, _, err := rt.book.Map(repo)
	if err != nil {
		fail(w, err)
		return
	}
	graphs, err := rt.book.Graphs(repo)
	if err != nil {
		fail(w, err)
		return
	}
	suspects, err := rt.book.Suspects(repo)
	if err != nil {
		fail(w, err)
		return
	}
	res, err := rt.AI(r.Context(), wire.AITask{Schema: 1, ID: "testMap:" + repo, Kind: "testMap",
		Input: askInput(outline, current.Suites, graphs, suspects, mode)})
	if err != nil {
		server.WriteError(w, http.StatusConflict, err.Error())
		return
	}
	suites, notes, err := parseSuites(res.Text, graphs)
	if err != nil {
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	rt.keep(w, r, repo, wire.TestMapProposal{Mode: mode, Base: current.Revision, Suites: suites, Notes: notes, Engine: res.Engine})
}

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

func askInput(o wire.TestMapOutline, current []wire.TestMapSuite, graphs []wire.TestGraph, suspects []wire.TestSuspect, mode string) wire.AIInput {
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
	return wire.AIInput{Text: outlineText(o, promptBudget), Context: ctx}
}

// outlineText gives the paths that fit the budget. A cut outline ends with the file count of each folder.
func outlineText(o wire.TestMapOutline, budget int) string {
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

var suiteKinds = []wire.TestMapKind{wire.TestMapSwiftPM, wire.TestMapGo, wire.TestMapXcode, wire.TestMapNode,
	wire.TestMapCargo, wire.TestMapAI, wire.TestMapManual}

// parseSuites reads the suites of an AI reply. It refuses suites that a map cannot hold.
func parseSuites(text string, graphs []wire.TestGraph) ([]wire.TestMapSuite, []string, error) {
	raw, ok := ai.Object(text)
	if !ok {
		return nil, nil, errors.New("The reply is not a JSON object.")
	}
	var in reply
	if json.Unmarshal(raw, &in) != nil {
		return nil, nil, errors.New("The reply does not have the shape of a test map.")
	}
	if len(in.Suites) == 0 {
		return nil, nil, errors.New("The reply has no suites.")
	}
	var suites []wire.TestMapSuite
	for _, s := range in.Suites {
		kind, root := wire.TestMapKind(s.Kind), s.Root
		if kind == "" {
			kind = wire.TestMapAI
		}
		if !slices.Contains(suiteKinds, kind) {
			return nil, nil, fmt.Errorf("Unknown suite kind %s.", kind)
		}
		if root == "" {
			root = "."
		}
		suite := wire.TestMapSuite{ID: string(kind) + ":" + root, Kind: kind, Root: root, Command: s.Command}
		for _, u := range s.Units {
			suite.Units = append(suite.Units, wire.TestMapUnit{Name: u.Name, Globs: u.Globs, Args: u.Args})
		}
		for _, r := range s.Rules {
			rule := wire.TestMapRule{Glob: r.Glob, Target: wire.TestMapTarget(r.Target), Source: wire.SourceAI, Note: r.Note}
			if rule.Target == wire.TargetUnits {
				rule.Units = r.Units
			}
			suite.Rules = append(suite.Rules, rule)
		}
		suites = append(suites, suite)
	}
	if err := Check(wire.TestMap{State: wire.TestMapActive, Suites: suites}, graphs...); err != nil {
		return nil, nil, err
	}
	return suites, slices.DeleteFunc(in.Notes, func(n string) bool { return n == "" }), nil
}
