// Package artifact keeps the artifact bundles of the daemon: the store, the target router,
// the This Mac host page, the comments and the routes.
package artifact

import (
	"slices"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/wire"
)

// Rule is why the router picked a target.
type Rule int

// The rules of the router, in the order that they win.
const (
	RuleFlag Rule = iota
	RuleCurrent
	RuleProject
	RuleDefault
)

func (r Rule) String() string {
	switch r {
	case RuleFlag:
		return "flag"
	case RuleCurrent:
		return "existing copy"
	case RuleProject:
		return "project setting"
	default:
		return "default"
	}
}

// Pick gives the target of a publish: the flag, the target of the existing copy, the project
// setting, or This Mac. Pure.
func Pick(flag, current, project string) (string, Rule) {
	switch {
	case flag != "":
		return flag, RuleFlag
	case current != "":
		return current, RuleCurrent
	case project != "":
		return project, RuleProject
	default:
		return "mac", RuleDefault
	}
}

// Fit is how a bundle fits a target.
type Fit int

// The fits of the format table.
const (
	FitOK Fit = iota
	FitStatic
	FitPartial
	FitRefused
)

// FitOf gives the fit of a bundle on a target, with the reason of a refusal or the note of a
// partial fit. Tier A fits everywhere. Tier B fits on mac and trebi and needs a static copy on
// claude. Tier C with trebi.use is partial on mac and refused on claude. Tier C with claude.use
// fits on claude only.
func FitOf(r artifacts.Report, target string) (Fit, string) {
	kind, _, err := wire.ParseArtifactTarget(target)
	if err != nil {
		return FitRefused, err.Error()
	}
	if kind == "" {
		kind = "mac"
	}
	has := func(use string) bool { return slices.Contains(r.Uses, use) }
	switch r.Tier {
	case artifacts.TierA:
		return FitOK, ""
	case artifacts.TierB:
		if kind == "claude" {
			return FitStatic, ""
		}
		return FitOK, ""
	case artifacts.TierC:
		if has("claude.use") {
			if kind == "claude" {
				return FitOK, ""
			}
			return FitRefused, targetName(kind) + " cannot serve a page that uses claude.use."
		}
		if has("trebi.use") {
			switch kind {
			case "mac":
				return FitPartial, "This Mac offers comments and user. The other trebi.use capabilities return null."
			case "trebi":
				return FitOK, ""
			default:
				return FitRefused, "Claude cannot serve a page that uses trebi.use."
			}
		}
		return FitRefused, targetName(kind) + " cannot serve this page."
	}
	return FitOK, ""
}

func targetName(kind string) string {
	if kind == "claude" {
		return "Claude"
	}
	if kind == "trebi" {
		return "Trebi"
	}
	return "This Mac"
}
