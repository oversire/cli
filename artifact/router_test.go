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
		{"trebi", "claude", "mac", "trebi", RuleFlag},
		{"", "claude:btd", "mac", "claude:btd", RuleCurrent},
		{"", "", "trebi", "trebi", RuleProject},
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
		{"A trebi", plain, "trebi", FitOK, ""},
		{"B mac", doc, "mac", FitOK, ""},
		{"B claude", doc, "claude", FitStatic, ""},
		{"B trebi", doc, "trebi", FitOK, ""},
		{"C claude mac", claude, "mac", FitRefused, "This Mac cannot serve a page that uses claude.use."},
		{"C claude claude", claude, "claude:btd", FitOK, ""},
		{"C claude trebi", claude, "trebi", FitRefused, "Trebi cannot serve a page that uses claude.use."},
		{"C trebi mac", trebi, "mac", FitPartial, "This Mac offers comments and user. The other trebi.use capabilities return null."},
		{"C trebi trebi", trebi, "trebi", FitOK, ""},
		{"C trebi claude", trebi, "claude", FitRefused, "Claude cannot serve a page that uses trebi.use."},
		{"other", artifacts.Report{Tier: artifacts.TierC}, "mac", FitRefused, "This Mac cannot serve this page."},
		{"bad target", plain, "cloud", FitRefused, `The target "cloud" is not mac, claude, claude:<name> or trebi.`},
	}
	for _, c := range cases {
		fit, reason := FitOf(c.rep, c.target)
		if fit != c.fit || reason != c.reason {
			t.Errorf("%s: FitOf = %v, %q; want %v, %q", c.name, fit, reason, c.fit, c.reason)
		}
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
