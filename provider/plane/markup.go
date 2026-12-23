package plane

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// This is a port of PlaneMarkup.swift. The app and the daemon write the same docs, so the output is byte-equal.

// markdown turns the editor HTML of Plane into Markdown. name gives the name of a mentioned user, or "".
func markdown(html string, name func(id string) string) string {
	var w writer
	for i := 0; i < len(html); {
		if html[i] == '<' {
			end := strings.IndexByte(html[i:], '>')
			if end < 0 {
				w.text(html[i:]) // an open "<" is text
				break
			}
			t := parseTag(html[i+1 : i+end])
			i += end + 1
			if t.name == "mention-component" && !t.closing {
				who := name(t.attrs["entity_identifier"])
				if entity, ok := t.attrs["entity_name"]; who == "" && ok && entity != "user_mention" {
					who = entity
				} else if who == "" {
					who = "someone"
				}
				w.text("@" + who)
				continue
			}
			w.tag(t)
			continue
		}
		next := strings.IndexByte(html[i:], '<')
		if next < 0 {
			next = len(html) - i
		}
		w.text(decodeEntities(html[i : i+next]))
		i += next
	}
	return w.finish()
}

// entities is the list of the Swift code, with amp last. html.UnescapeString decodes more.
var entities = [][2]string{{"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&#39;", "'"}, {"&#x27;", "'"},
	{"&nbsp;", " "}, {"&#160;", " "}, {"&amp;", "&"}}

func decodeEntities(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	for _, e := range entities {
		s = strings.ReplaceAll(s, e[0], e[1])
	}
	return s
}

type tag struct {
	name    string
	closing bool
	attrs   map[string]string
}

var (
	tagNameRE = regexp.MustCompile(`^[\p{L}\p{N}-]*`)
	attrRE    = regexp.MustCompile(`([\p{L}\p{M}\p{N}_:-]+)[\s\p{Z}]*=[\s\p{Z}]*("([^"]*)"|'([^']*)'|([^\s\p{Z}>]+))`)
)

func parseTag(raw string) tag {
	s, closing := strings.CutPrefix(strings.TrimSpace(raw), "/")
	s = strings.TrimSuffix(s, "/")
	name := tagNameRE.FindString(s)
	t := tag{name: strings.ToLower(name), closing: closing, attrs: map[string]string{}}
	for _, m := range attrRE.FindAllStringSubmatch(s[len(name):], -1) {
		t.attrs[strings.ToLower(m[1])] = decodeEntities(m[3] + m[4] + m[5])
	}
	return t
}

type listLevel struct {
	ordered bool
	n       int
}

type table struct{ row, cells int }

type writer struct {
	out      []byte
	lists    []listLevel
	links    []string
	quotes   []int
	pre      bool
	itemOpen bool // a list marker was written and the item has no text yet
	table    *table
}

func (w *writer) add(s ...string) {
	for _, part := range s {
		w.out = append(w.out, part...)
	}
}

func (w *writer) ends(s string) bool {
	return strings.HasSuffix(string(w.out[max(0, len(w.out)-len(s)):]), s)
}

func (w *writer) newLine() {
	if !w.ends("\n") {
		w.add("\n")
	}
}

func (w *writer) indent() string { return strings.Repeat("  ", max(0, len(w.lists)-1)) }

func isSpace(r rune) bool { return r == '\t' || unicode.Is(unicode.Zs, r) }

func (w *writer) text(t string) {
	if w.pre {
		w.add(t)
		return
	}
	flat := strings.ReplaceAll(t, "\n", " ")
	if w.table != nil {
		flat = strings.ReplaceAll(flat, "|", `\|`)
	}
	if strings.TrimFunc(flat, isSpace) == "" && (len(w.out) == 0 || w.ends("\n") || w.ends(" ")) {
		return
	}
	w.add(flat)
	w.itemOpen = false
}

// block makes a blank line before a block, or one new line inside a list.
func (w *writer) block() {
	if len(w.out) == 0 {
		return
	}
	if len(w.lists) > 0 {
		w.newLine()
		return
	}
	for !w.ends("\n\n") {
		w.add("\n")
	}
}

var inCell = []string{"p", "div", "br", "ul", "ol", "li", "h1", "h2", "h3", "h4", "h5", "h6"}

var marks = map[string]string{"strong": "**", "b": "**", "em": "_", "i": "_", "s": "~~", "del": "~~", "strike": "~~"}

func (w *writer) tag(t tag) {
	open := !t.closing
	// A table cell holds one line. Its paragraphs and breaks become spaces.
	if w.table != nil && slices.Contains(inCell, t.name) {
		if (t.name == "br" || !open) && !w.ends(" ") {
			w.add(" ")
		}
		return
	}
	switch t.name {
	case "table":
		if open {
			w.block()
			w.table = &table{}
		} else {
			w.table = nil
			w.add("\n")
		}
	case "p", "div":
		switch {
		case open && w.itemOpen:
		case open && len(w.lists) > 0:
			w.newLine()
			w.add(w.indent(), "  ")
		case open:
			w.block()
		case len(w.lists) == 0:
			w.add("\n\n")
		}
	case "h1", "h2", "h3", "h4", "h5", "h6":
		if open {
			w.block()
			level, _ := strconv.Atoi(t.name[1:])
			w.add(strings.Repeat("#", level), " ")
		} else {
			w.add("\n\n")
		}
	case "br":
		if len(w.lists) == 0 {
			w.add("\n")
		} else {
			w.add("\n", w.indent(), "  ")
		}
	case "strong", "b", "em", "i", "s", "del", "strike":
		w.add(marks[t.name])
	case "code":
		if !w.pre {
			w.add("`")
		}
	case "pre":
		if open {
			w.block()
			lang, ok := strings.CutPrefix(t.attrs["class"], "language-")
			if !ok {
				lang = ""
			}
			w.add("```", lang, "\n")
			w.pre = true
		} else {
			w.pre = false
			w.newLine()
			w.add("```\n\n")
		}
	case "a":
		if open {
			w.links = append(w.links, t.attrs["href"])
			w.add("[")
			return
		}
		href := ""
		if n := len(w.links); n > 0 {
			href, w.links = w.links[n-1], w.links[:n-1]
		}
		w.add("](", href, ")")
	case "img", "image-component":
		// Plane keeps the asset id in src.
		if src := t.attrs["src"]; open && src != "" {
			w.add("![](", src, ")")
		}
	case "ul", "ol":
		if open {
			if len(w.lists) == 0 {
				w.block()
			}
			w.lists = append(w.lists, listLevel{ordered: t.name == "ol"})
			return
		}
		if len(w.lists) > 0 {
			w.lists = w.lists[:len(w.lists)-1]
		}
		if len(w.lists) == 0 {
			w.add("\n\n")
		}
	case "li":
		if open && len(w.lists) > 0 {
			w.listItem(t)
		}
	case "blockquote":
		if open {
			w.block()
			w.quotes = append(w.quotes, len(w.out))
		} else {
			w.closeQuote()
		}
	case "hr":
		if open {
			w.block()
			w.add("---\n\n")
		}
	case "tr":
		w.tableRow(open)
	case "td", "th":
		if !open && w.table != nil {
			for w.ends(" ") && !w.ends("| ") {
				w.out = w.out[:len(w.out)-1]
			}
			w.add(" | ")
			w.table.cells++
		}
	}
}

func (w *writer) listItem(t tag) {
	if len(w.out) > 0 {
		w.newLine()
	}
	l := &w.lists[len(w.lists)-1]
	l.n++
	marker := "- "
	if l.ordered {
		marker = strconv.Itoa(l.n) + ". "
	}
	if checked, ok := t.attrs["data-checked"]; ok {
		if checked == "true" {
			marker += "[x] "
		} else {
			marker += "[ ] "
		}
	}
	w.add(w.indent(), marker)
	w.itemOpen = true
}

func (w *writer) closeQuote() {
	n := len(w.quotes)
	if n == 0 {
		return
	}
	start := w.quotes[n-1]
	w.quotes = w.quotes[:n-1]
	if start > len(w.out) {
		return
	}
	body := strings.TrimSpace(string(w.out[start:]))
	w.out = w.out[:start]
	w.add("> ", strings.ReplaceAll(body, "\n", "\n> "), "\n\n")
}

func (w *writer) tableRow(open bool) {
	switch {
	case w.table == nil:
	case open:
		w.add("| ")
		w.table.cells = 0
	default:
		for w.ends(" ") {
			w.out = w.out[:len(w.out)-1]
		}
		w.add("\n")
		if w.table.row == 0 {
			w.add("|", strings.Repeat(" --- |", max(1, w.table.cells)), "\n")
		}
		w.table.row++
	}
}

var blankLines = regexp.MustCompile(`\n{3,}`)

func (w *writer) finish() string {
	lines := strings.Split(string(w.out), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.TrimSpace(blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
