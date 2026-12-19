package artifact

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi-artifacts"
)

func TestPickRuleOrder(t *testing.T) {
	cases := []struct {
		flag, current, project string
		target                 string
		rule                   Rule
	}{
		{"claude:btd", "claude", "mac", "claude:btd", RuleFlag},
		{"", "claude:btd", "mac", "claude:btd", RuleCurrent},
		{"", "", "mac", "mac", RuleProject},
		{"", "", "", "mac", RuleDefault},
	}
	for _, c := range cases {
		target, rule := Pick(c.flag, c.current, c.project)
		if target != c.target || rule != c.rule {
			t.Errorf("Pick(%q, %q, %q) = %q, %v", c.flag, c.current, c.project, target, rule)
		}
	}
	if RuleFlag.String() != "flag" || RuleCurrent.String() != "existing copy" || RuleProject.String() != "project setting" || RuleDefault.String() != "default" {
		t.Error("the rule names changed")
	}
}

func TestFitTable(t *testing.T) {
	plain := artifacts.Report{Tier: artifacts.TierA}
	doc := artifacts.Report{Tier: artifacts.TierB}
	claude := artifacts.Report{Tier: artifacts.TierC, Uses: []string{"claude.use"}}
	trebi := artifacts.Report{Tier: artifacts.TierC, Uses: []string{"trebi.use"}}
	cases := []struct {
		name   string
		rep    artifacts.Report
		target string
		fit    Fit
		reason string
	}{
		{"A mac", plain, "mac", FitOK, ""},
		{"A claude", plain, "claude:btd", FitOK, ""},
		{"B mac", doc, "mac", FitOK, ""},
		{"B claude", doc, "claude", FitStatic, ""},
		{"C claude mac", claude, "mac", FitRefused, "This Mac cannot serve a page that uses claude.use."},
		{"C claude claude", claude, "claude:btd", FitOK, ""},
		{"C trebi mac", trebi, "mac", FitPartial, "This Mac offers data, assets, downloads, comments and user. The other trebi.use capabilities return null."},
		{"C trebi claude", trebi, "claude", FitRefused, "Claude cannot serve a page that uses trebi.use."},
		{"other", artifacts.Report{Tier: artifacts.TierC}, "mac", FitRefused, "This Mac cannot serve this page."},
		{"bad target", plain, "cloud", FitRefused, `The target "cloud" is not mac, claude or claude:<name>.`},
	}
	for _, c := range cases {
		fit, reason := FitOf(c.rep, c.target)
		if fit != c.fit || reason != c.reason {
			t.Errorf("%s: FitOf = %v, %q; want %v, %q", c.name, fit, reason, c.fit, c.reason)
		}
	}
}

// TestFitOfMacCapabilities checks the fit of a page that uses trebi.use on This Mac: it fits
// when This Mac serves each capability that it declares (OVERSIRE-1007).
func TestFitOfMacCapabilities(t *testing.T) {
	served := artifacts.Report{Tier: artifacts.TierC, Uses: []string{"trebi.use"}, Capabilities: []artifacts.Capability{"db", "assets", "user", "comments", "downloads"}}
	cases := []struct {
		name   string
		caps   []artifacts.Capability
		target string
		fit    Fit
		reason string
	}{
		{"all served", served.Capabilities, "mac", FitOK, ""},
		{"db only", []artifacts.Capability{"db"}, "mac", FitOK, ""},
		{"ask", []artifacts.Capability{"db", "ask"}, "mac", FitPartial, "This Mac offers data, assets, downloads, comments and user. ask returns null."},
		{"ask and connectors", []artifacts.Capability{"ask", "connectors"}, "mac", FitPartial, "This Mac offers data, assets, downloads, comments and user. ask, connectors return null."},
		{"no capabilities", nil, "mac", FitPartial, "This Mac offers data, assets, downloads, comments and user. The other trebi.use capabilities return null."},
		{"served on claude", served.Capabilities, "claude", FitRefused, "Claude cannot serve a page that uses trebi.use."},
	}
	for _, c := range cases {
		rep := artifacts.Report{Tier: artifacts.TierC, Uses: []string{"trebi.use"}, Capabilities: c.caps}
		fit, reason := FitOf(rep, c.target)
		if fit != c.fit || reason != c.reason {
			t.Errorf("%s: FitOf = %v, %q; want %v, %q", c.name, fit, reason, c.fit, c.reason)
		}
	}
	// The record keeps the names of the capabilities, and the report of the record gives them back.
	rec := Record{Tier: "C", Uses: []string{"trebi.use"}, Capabilities: capabilityNames(served.Capabilities)}
	if fit, reason := FitOf(reportOf(rec), "mac"); fit != FitOK || reason != "" {
		t.Errorf("the record of a served page gives %v, %q", fit, reason)
	}
	if names := capabilityNames(nil); names != nil {
		t.Errorf("no capability gave %v", names)
	}
}

func TestNormalName(t *testing.T) {
	dir := "/tmp/UI Preview"
	if got, err := NormalName("./UI Preview", dir); err != nil || got != "ui-preview" {
		t.Errorf("--name: %q %v", got, err)
	}
	if got, err := NormalName("", dir); err != nil || got != "ui-preview" {
		t.Errorf("folder: %q %v", got, err)
	}
	if got, err := NormalName("My_Artifact 2!", dir); err != nil || got != "my-artifact-2" {
		t.Errorf("chars: %q %v", got, err)
	}
	if _, err := NormalName(strings.Repeat("a", 65), dir); err == nil || !strings.Contains(err.Error(), "1 to 64") {
		t.Errorf("long: %v", err)
	}
	if _, err := NormalName("!!!", dir); err == nil {
		t.Error("only punctuation gave a name")
	}
}

func TestFitOfDesignCanvas(t *testing.T) {
	design := artifacts.Report{Tier: artifacts.TierB, Design: true}
	if fit, reason := FitOf(design, "mac"); fit != FitOK || reason != "" {
		t.Errorf("mac: %v %q", fit, reason)
	}
	want := "Claude has the Design canvas in its own format; this copy runs on This Mac."
	if fit, reason := FitOf(design, "claude:btd"); fit != FitRefused || reason != want {
		t.Errorf("claude: %v %q", fit, reason)
	}
	// The record keeps Design, and the report of the record gives it back.
	rec := Record{Tier: "B", Design: true}
	if fit, reason := FitOf(reportOf(rec), "claude"); fit != FitRefused || reason != want {
		t.Errorf("the record of a Design canvas on claude: %v %q", fit, reason)
	}
	if fit, reason := FitOf(reportOf(Record{Tier: "B"}), "claude"); fit != FitStatic || reason != "" {
		t.Errorf("a plain Tier B page on claude: %v %q", fit, reason)
	}
}
