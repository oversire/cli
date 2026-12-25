package plane_test

import (
	"testing"

	"github.com/oversire/cli/provider/plane"
)

func TestMarkdownExport(t *testing.T) {
	const in = `<h2>Plan</h2><p>Ask <mention-component entity_identifier="u1" entity_name="user_mention"></mention-component></p>` +
		`<ul data-type="taskList"><li data-checked="true"><p>done</p></li></ul><image-component src="a1"></image-component>`
	const want = "## Plan\n\nAsk @Ann\n\n- [x] done\n\n![](a1)"
	if got := plane.Markdown(in, func(string) string { return "Ann" }); got != want {
		t.Errorf("Markdown = %q, want %q", got, want)
	}
}
