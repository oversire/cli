package plane_test

import (
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/plane"
)

func TestMarkdownExport(t *testing.T) {
	for _, c := range []struct{ name, html, want string }{
		{"blocks", `<h2>Plan</h2><p>Ask <mention-component entity_identifier="u1" entity_name="user_mention"></mention-component></p>` +
			`<ul data-type="taskList"><li data-checked="true"><p>done</p></li></ul><image-component src="a1"></image-component>`,
			"## Plan\n\nAsk @Ann\n\n- [x] done\n\n![](a1)"},
		{"hard breaks", `<p>a<br>b<br></p><ul><li><p>c<br>d</p></li></ul><blockquote><p>e<br>f<br></p></blockquote>`,
			"a  \nb\n\n- c  \n  d\n\n> e  \n> f"},
		{"no hard break in a table or in code", `<table><tr><td><p>a<br>b</p></td></tr></table><pre><code>c<br>d</code></pre><p><code>e<br>f</code></p>`,
			"| a b |\n| --- |\n\n```\nc\nd\n```\n\n`e\nf`"},
		{"no hard break in a fence of words", "<p>z<br><code></code>`go<br>a<br>```<br>b<br>c</p>", "z\n```go\na\n```\nb  \nc"},
		{"the indent of a marker", "<ol>" + strings.Repeat("<li><p>a</p></li>", 9) + "<li><p>b</p><p>c</p><ul><li><p>d</p></li></ul></li></ol>",
			"1. a\n2. a\n3. a\n4. a\n5. a\n6. a\n7. a\n8. a\n9. a\n10. b\n\n    c\n    - d"},
		{"code in a list item", "<ol><li><p>a</p><pre><code>b\n\nc\n</code></pre></li><li><pre class=\"language-go\"><code>d</code></pre></li></ol>",
			"1. a\n   ```\n   b\n\n   c\n   ```\n2. ```go\n   d\n   ```"},
		{"a table in a list item", "<ul><li><p>a</p><table><tr><th><p>h</p></th></tr><tr><td><p>c</p></td></tr></table><ul><li><p>b</p></li></ul></li></ul>",
			"- a\n\n  | h |\n  | --- |\n  | c |\n\n  - b"},
		{"text after code in a list item", "<ul><li><p>a</p><pre><code>b</code></pre>c <strong>d</strong></li><li><pre><code>e</code></pre><code>f</code></li></ul>",
			"- a\n  ```\n  b\n  ```\n\n  c **d**\n- ```\n  e\n  ```\n\n  `f`"},
		{"a code with backticks", "<p><code>```word</code> <code>a``b</code><br><code>`x<br><br>y</code></p>" +
			"<ul><li><p><code>``</code></p></li></ul><table><tr><th><p><code>a`|b</code></p></th></tr></table><h2><code> z` </code></h2>",
			"```` ```word ```` ```a``b```  \n`` `x  y ``\n\n- ``` `` ```\n\n| ``a`\\|b`` |\n| --- |\n\n## ``  z`  ``"},
		{"a code with no end tag or a quote in it", "<p><code>a`b</p><blockquote><code>`c</blockquote></code>", "`a`b\n\n> ``c\n\n`"},
	} {
		if got := plane.Markdown(c.html, func(string) string { return "Ann" }); got != c.want {
			t.Errorf("%s: Markdown = %q, want %q", c.name, got, c.want)
		}
	}
}
