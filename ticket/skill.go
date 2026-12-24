// Package ticket holds the oversire agent skill (OVERSIRE-434): its body, its install, the session ledger
// of each ticket, and the transcript pack. The body ships in the binary, so the skill and the CLI agree.
package ticket

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"text/template"
)

//go:embed skill/*.md
var files embed.FS

// Context is what the body tells the agent about this session.
type Context struct {
	Version, Machine, Cwd, Session, Harness string
	Items                                   []string // the tickets bound to the session
	Review                                  SkillReview
}

// UnknownReviewLine is the review line when the app does not tell how the project reviews code.
const UnknownReviewLine = "- Review: unknown. Set the workspace folder in Project settings › Links, or run: oversire project links --root DIR."

// SkillReview is how the project of the session reviews code (OVERSIRE-615). The app writes the line.
// Mode is "pr", "local" or "unknown". An empty Mode is the local text with no line.
type SkillReview struct {
	Mode                string
	Line                string
	Base                string // the base branch of the PR; empty is the default of the repo
	Merge               string // squash, merge or rebase
	ShipMerges, Cleanup bool
}

// ImpactedTests is the test scope of each agent in each project. The skill, the prompt of a worker, the worker text
// of a conductor run and the fix prompt of a review hold it.
const ImpactedTests = "Run only the impacted tests, through `oversire verify -- <command>`. A test is impacted when it covers code of your diff: " +
	"the tests of the changed packages, modules or files, of the direct callers of a changed exported name, and of the readers of a changed shared file " +
	"(a contract, a schema, a fixture). The impacted tests must cover each changed behavior. Do not run a full suite. " +
	"Do not run a test again when its inputs did not change."

type Skill struct {
	fs   fs.FS
	tmpl *template.Template
}

func NewSkill() *Skill {
	sub, _ := fs.Sub(files, "skill")
	t := template.Must(template.New("").Funcs(template.FuncMap{"join": strings.Join, "impactedTests": func() string { return ImpactedTests }}).ParseFS(sub, "*.md"))
	return &Skill{fs: sub, tmpl: t}
}

// Files gives the raw body files.
func (s *Skill) Files() fs.FS { return s.fs }

// Verbs gives the verbs that have a body. A file that starts with _ holds shared parts.
func (s *Skill) Verbs() []string {
	names, _ := fs.Glob(s.fs, "*.md")
	var out []string
	for _, n := range names {
		if v := strings.TrimSuffix(n, ".md"); v != "main" && !strings.HasPrefix(v, "_") {
			out = append(out, v)
		}
	}
	return out
}

// Body renders the main body (verb "") or the body of one verb.
func (s *Skill) Body(verb string, c Context) (string, error) {
	name := "main.md"
	if verb != "" {
		if !slices.Contains(s.Verbs(), verb) {
			return "", fmt.Errorf("unknown skill verb %q (one of %s)", verb, strings.Join(s.Verbs(), ", "))
		}
		name = path.Base(verb) + ".md"
	}
	var b bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&b, name, c); err != nil {
		return "", err
	}
	return b.String(), nil
}
