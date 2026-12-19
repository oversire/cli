// Package artifact keeps the artifact bundles of the daemon: the store, the target router,
// the This Mac host page, the comments and the routes.
package artifact

import (
	"slices"
	"strings"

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

// macServed are the capabilities of trebi.use that This Mac serves (OVERSIRE-1007). Ask and
// connectors stay off.
//
//nolint:gochecknoglobals // static table, never mutated
var macServed = map[artifacts.Capability]bool{
	artifacts.CapDB: true, artifacts.CapAssets: true, artifacts.CapDownloads: true, artifacts.CapComments: true, artifacts.CapUser: true,
}

// FitOf gives the fit of a bundle on a target, with the reason of a refusal or the note of a
// partial fit. Tier A fits everywhere. Tier B fits on mac and needs a static copy on claude,
// but a Design canvas fits on mac only: Claude has it in its own format (OVERSIRE-1011).
// Tier C with trebi.use fits on mac when This Mac serves each capability that the bundle
// declares, is partial on mac else, and is refused on claude. Tier C with claude.use fits on
// claude only.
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
			if r.Design {
				return FitRefused, "Claude has the Design canvas in its own format; this copy runs on This Mac."
			}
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
			if kind == "mac" {
				return fitMac(r.Capabilities)
			}
			return FitRefused, "Claude cannot serve a page that uses trebi.use."
		}
		return FitRefused, targetName(kind) + " cannot serve this page."
	}
	return FitOK, ""
}

// fitMac gives the fit of a page that uses trebi.use on This Mac. A bundle whose capabilities
// are all served fits. Else the fit is partial, with the capabilities that return null. The
// record of an old daemon names no capability: the fit stays partial.
func fitMac(caps []artifacts.Capability) (Fit, string) {
	var off []string
	for _, c := range caps {
		if !macServed[c] {
			off = append(off, string(c))
		}
	}
	switch {
	case len(caps) > 0 && len(off) == 0:
		return FitOK, ""
	case len(off) == 1:
		return FitPartial, "This Mac offers data, assets, downloads, comments and user. " + off[0] + " returns null."
	case len(off) > 1:
		return FitPartial, "This Mac offers data, assets, downloads, comments and user. " + strings.Join(off, ", ") + " return null."
	}
	return FitPartial, "This Mac offers data, assets, downloads, comments and user. The other trebi.use capabilities return null."
}

// reportOf gives the report shape of a record, for FitOf. A record of an old daemon has no
// capabilities: its fit stays the one that the daemon gave at the save.
func reportOf(rec Record) artifacts.Report {
	caps := make([]artifacts.Capability, len(rec.Capabilities))
	for i, c := range rec.Capabilities {
		caps[i] = artifacts.Capability(c)
	}
	return artifacts.Report{Tier: artifacts.Tier(rec.Tier), Uses: rec.Uses, Capabilities: caps, Design: rec.Design}
}

// capabilityNames gives the names of the capabilities of a report.
func capabilityNames(caps []artifacts.Capability) []string {
	if len(caps) == 0 {
		return nil
	}
	out := make([]string, len(caps))
	for i, c := range caps {
		out[i] = string(c)
	}
	return out
}

func targetName(kind string) string {
	if kind == "claude" {
		return "Claude"
	}
	return "This Mac"
}
