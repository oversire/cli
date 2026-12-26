package testmap

import (
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

const (
	maxSuites = 20
	maxRules  = 500
	maxUnits  = 2000
)

// Check refuses a map that the selector cannot use. graphs gives the units of the adapter suites, when they are known.
func Check(m checks.TestMap, graphs ...checks.TestGraph) error {
	if m.State != checks.TestMapActive && m.State != checks.TestMapOff {
		return fmt.Errorf("The state %q is not known.", m.State) //nolint:staticcheck // a person reads the text
	}
	if len(m.Suites) > maxSuites {
		return fmt.Errorf("The map has %d suites. The limit is %d.", len(m.Suites), maxSuites) //nolint:staticcheck // a person reads the text
	}
	units, ids := 0, map[string]bool{}
	for _, s := range m.Suites {
		if s.ID != string(s.Kind)+":"+s.Root {
			return fmt.Errorf("The suite id %q is not %s:%s.", s.ID, s.Kind, s.Root) //nolint:staticcheck // a person reads the text
		}
		if ids[s.ID] {
			return fmt.Errorf("The suite %s is in the map two times.", s.ID) //nolint:staticcheck // a person reads the text
		}
		ids[s.ID] = true
		if err := checkSuite(s, graphs); err != nil {
			return err
		}
		units += len(s.Units)
	}
	if units > maxUnits {
		return fmt.Errorf("The map has %d units. The limit is %d.", units, maxUnits) //nolint:staticcheck // a person reads the text
	}
	return nil
}

func checkSuite(s checks.TestMapSuite, graphs []checks.TestGraph) error {
	if s.Root != "." {
		if err := CheckGlob(s.Root); err != nil {
			return err
		}
	}
	if len(s.Rules) > maxRules {
		return fmt.Errorf("The suite %s has %d rules. The limit is %d.", s.ID, len(s.Rules), maxRules) //nolint:staticcheck // a person reads the text
	}
	if (s.Kind == checks.TestMapAI || s.Kind == checks.TestMapManual) && len(s.Command) == 0 {
		return fmt.Errorf("The suite %s has no command.", s.ID) //nolint:staticcheck // a person reads the text
	}
	known, err := checkUnits(s)
	if err != nil {
		return err
	}
	graphKnown := false
	for _, g := range graphs {
		if g.Suite == s.ID {
			graphKnown = true
			for _, u := range g.Units {
				known[u.Name] = true
			}
		}
	}
	// The units of an adapter suite are known only with its graph.
	unitsKnown := len(s.Units) > 0 || graphKnown
	for _, r := range s.Rules {
		if err := checkRule(s.ID, r, known, unitsKnown); err != nil {
			return err
		}
	}
	return nil
}

// checkUnits checks the map units of s and gives their names.
func checkUnits(s checks.TestMapSuite) (map[string]bool, error) {
	known := map[string]bool{}
	for _, u := range s.Units {
		if u.Name == "" {
			return nil, fmt.Errorf("A unit of %s has no name.", s.ID) //nolint:staticcheck // a person reads the text
		}
		if known[u.Name] {
			return nil, fmt.Errorf("The unit %s is in %s two times.", u.Name, s.ID) //nolint:staticcheck // a person reads the text
		}
		known[u.Name] = true
		for _, g := range u.Globs {
			if err := CheckGlob(g); err != nil {
				return nil, fmt.Errorf("%s/%s: %w", s.ID, u.Name, err)
			}
		}
	}
	return known, nil
}

// checkRule checks one rule of the suite. With unitsKnown false, the rule can name each unit.
func checkRule(suite string, r checks.TestMapRule, known map[string]bool, unitsKnown bool) error {
	if err := CheckGlob(r.Glob); err != nil {
		return fmt.Errorf("%s: %w", suite, err)
	}
	switch r.Target {
	case checks.TargetAll, checks.TargetNone:
	case checks.TargetUnits:
		if len(r.Units) == 0 {
			return fmt.Errorf("The rule %s of %s names no unit.", r.Glob, suite) //nolint:staticcheck // a person reads the text
		}
		if !unitsKnown {
			return nil
		}
		for _, u := range r.Units {
			if !known[u] {
				return fmt.Errorf("The rule %s of %s names the unit %s, which is not known.", r.Glob, suite, u) //nolint:staticcheck // a person reads the text
			}
		}
	default:
		return fmt.Errorf("The rule %s of %s has the target %q, which is not known.", r.Glob, suite, r.Target) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// DefaultRules are the none rules of a new suite: files that no test reads.
func DefaultRules() []checks.TestMapRule {
	var out []checks.TestMapRule
	for _, g := range []string{"**/*.md", "docs/**", "LICENSE*", ".github/**", ".gitignore"} {
		out = append(out, checks.TestMapRule{Glob: g, Target: checks.TargetNone, Source: checks.SourceDefault})
	}
	return out
}

// Change is the difference of two maps, or of two graphs. The texts are "<suite> <glob> -> <target>" and "<suite> <unit>".
type Change struct {
	RulesAdded, RulesRemoved, UnitsAdded, UnitsRemoved []string
}

func (c Change) Empty() bool {
	return len(c.RulesAdded)+len(c.RulesRemoved)+len(c.UnitsAdded)+len(c.UnitsRemoved) == 0
}

// Added and Removed give the lists of the event payload.
func (c Change) Added() []string   { return append(slices.Clone(c.RulesAdded), c.UnitsAdded...) }
func (c Change) Removed() []string { return append(slices.Clone(c.RulesRemoved), c.UnitsRemoved...) }

// Summary is a short text such as "2 rules added, 1 unit removed". It is "no change" for an empty change.
func (c Change) Summary() string {
	var parts []string
	for _, p := range []struct {
		n         int
		one, verb string
	}{{len(c.RulesAdded), "rule", "added"}, {len(c.RulesRemoved), "rule", "removed"}, {len(c.UnitsAdded), "unit", "added"}, {len(c.UnitsRemoved), "unit", "removed"}} {
		if p.n == 0 {
			continue
		}
		noun := p.one
		if p.n != 1 {
			noun += "s"
		}
		parts = append(parts, fmt.Sprintf("%d %s %s", p.n, noun, p.verb))
	}
	if len(parts) == 0 {
		return "no change"
	}
	return strings.Join(parts, ", ")
}

func ruleText(suite string, r checks.TestMapRule) string {
	t := string(r.Target)
	if r.Target == checks.TargetUnits {
		t = strings.Join(r.Units, ",")
	}
	return suite + " " + r.Glob + " -> " + t
}

// Diff gives the rules and the units that b adds to a or removes from a.
func Diff(a, b checks.TestMap) Change {
	set := func(m checks.TestMap) (rules, units []string) {
		for _, s := range m.Suites {
			for _, r := range s.Rules {
				rules = append(rules, ruleText(s.ID, r))
			}
			for _, u := range s.Units {
				units = append(units, s.ID+" "+u.Name)
			}
		}
		return rules, units
	}
	ar, au := set(a)
	br, bu := set(b)
	var c Change
	c.RulesAdded, c.RulesRemoved = minus(br, ar), minus(ar, br)
	c.UnitsAdded, c.UnitsRemoved = minus(bu, au), minus(au, bu)
	return c
}

// GraphDiff gives the units that b adds to a or removes from a.
func GraphDiff(a, b checks.TestGraph) Change {
	names := func(g checks.TestGraph) []string {
		var out []string
		for _, u := range g.Units {
			out = append(out, g.Suite+" "+u.Name)
		}
		return out
	}
	return Change{UnitsAdded: minus(names(b), names(a)), UnitsRemoved: minus(names(a), names(b))}
}

// minus gives the entries of a that are not in b, sorted.
func minus(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// unitCount gives the number of units of a map: the ai and manual units plus the graph units.
func unitCount(m checks.TestMap, graphs []checks.TestGraph) int {
	n := 0
	for _, s := range m.Suites {
		n += len(s.Units)
	}
	for _, g := range graphs {
		n += len(g.Units)
	}
	return n
}
