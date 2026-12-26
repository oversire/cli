package plane

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This is a port of PlaneMarkup.swift. The app and the daemon write the same docs, so the output is byte-equal.

// Markdown is markdown for cmd/plane-move, and goes away with that tool. Its text does not go back to Plane, so it
// keeps each line that Plane shows: a break is a hard break, and a paragraph of a list item stays a paragraph.
func Markdown(html string, name func(id string) string) string {
	return (&writer{move: true}).read(html, name)
}

// markdown turns the editor HTML of Plane into Markdown. name gives the name of a mentioned user, or "".
func markdown(html string, name func(id string) string) string { return (&writer{}).read(html, name) }

func (w *writer) read(html string, name func(id string) string) string {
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
var entities = [][2]string{{"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&#39;", "'"}, {"&#x27;", "'"}, //nolint:gochecknoglobals // a fixed table that no code changes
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
	s, closing := strings.CutPrefix(trimAll(raw), "/")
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
	width   int // of the marker of the last item
}

type table struct{ row, cells int }

// hardBreak marks a line that ends with a break of the text, until finish knows the next line.
const hardBreak = "\x03"

type writer struct {
	move     bool // the text does not go back to Plane
	span     int  // where the text of the open inline code starts, -1 when that is lost, or 0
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

// ends: as in Swift, "\r\n" is one character, so it does not end with "\n".
func (w *writer) ends(s string) bool {
	tail := string(w.out[max(0, len(w.out)-len(s)-1):])
	return strings.HasSuffix(tail, s) && (!strings.HasPrefix(s, "\n") || tail != "\r"+s)
}

func (w *writer) newLine() {
	if !w.ends("\n") {
		w.add("\n")
	}
}

// column is the indent below the markers of the first n lists.
func (w *writer) column(n int) string {
	width := 0
	for _, l := range w.lists[:n] {
		width += l.width
	}
	return strings.Repeat(" ", width)
}

// isSpace is CharacterSet.whitespaces of Swift. It has the zero width space.
func isSpace(r rune) bool { return r == '\t' || r == '\u200b' || unicode.Is(unicode.Zs, r) }

// trimAll trims as CharacterSet.whitespacesAndNewlines of Swift does.
func trimAll(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\u200b' })
}

func (w *writer) text(t string) {
	if w.pre {
		w.add(strings.ReplaceAll(t, "\n", "\n"+w.column(len(w.lists))))
		return
	}
	flat := strings.ReplaceAll(t, "\n", " ")
	if w.table != nil {
		flat = strings.ReplaceAll(flat, "|", `\|`)
	}
	if strings.TrimFunc(flat, isSpace) == "" && (len(w.out) == 0 || w.ends("\n") || w.ends(" ")) {
		return
	}
	w.resume()
	w.add(flat)
	w.itemOpen = false
}

// resume puts the indent of the list item before text that comes after its table or code.
func (w *writer) resume() {
	if w.move && !w.pre && w.table == nil && len(w.lists) > 0 && w.ends("\n") {
		w.add("\n", w.column(len(w.lists)))
	}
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

var inCell = []string{"p", "div", "br", "ul", "ol", "li", "h1", "h2", "h3", "h4", "h5", "h6"} //nolint:gochecknoglobals // a fixed table that no code changes

var marks = map[string]string{"strong": "**", "b": "**", "em": "_", "i": "_", "s": "~~", "del": "~~", "strike": "~~"} //nolint:gochecknoglobals // a fixed table that no code changes

func (w *writer) tag(t tag) {
	// A table cell holds one line. Its paragraphs and breaks become spaces.
	if w.table != nil && slices.Contains(inCell, t.name) {
		if (t.name == "br" || t.closing) && !w.ends(" ") {
			w.add(" ")
		}
		return
	}
	// Plane puts no fence and no quote in a code. A tag out of place can, and each moves or adds text.
	if w.span > 0 && (t.name == "pre" || t.name == "blockquote") {
		w.span = -1
	}
	if !w.inlineTag(t) {
		w.blockTag(t)
	}
}

// inlineTag writes a tag of the text of a line. It gives false for another tag.
func (w *writer) inlineTag(t tag) bool {
	open := !t.closing
	switch t.name {
	case "br":
		if w.move && !w.pre && w.span == 0 {
			w.add(hardBreak)
		}
		w.add("\n", w.column(len(w.lists)))
	case "strong", "b", "em", "i", "s", "del", "strike":
		if open {
			w.resume()
		}
		w.add(marks[t.name])
	case "code":
		switch {
		case w.pre:
		case open:
			w.resume()
			w.add("`")
			w.span = len(w.out)
		default:
			w.closeCode()
		}
	case "a":
		w.link(t)
	case "img", "image-component":
		// Plane keeps the asset id in src.
		if src := t.attrs["src"]; open && src != "" {
			w.resume()
			w.add("![](", src, ")")
		}
	default:
		return false
	}
	return true
}

// closeCode ends an inline code. A code with a backtick in it gets a longer mark, as CommonMark has it.
func (w *writer) closeCode() {
	start := w.span
	w.span = 0
	if start <= 0 || !bytes.ContainsRune(w.out[start:], '`') {
		w.add("`")
		return
	}
	code := string(w.out[start:])
	code = strings.ReplaceAll(code, "\n"+w.column(len(w.lists)), " ") // the reader takes a code of one line
	mark := "`"
	for strings.Contains(code, mark) {
		mark += "`"
	}
	if strings.HasPrefix(code, "`") || strings.HasSuffix(code, "`") || padded(code) {
		code = " " + code + " "
	}
	w.out = w.out[:start-1]
	w.add(mark, code, mark)
}

// padded tells if the reader takes one space off each end of the text of a code.
func padded(code string) bool {
	return len(code) > 1 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.Trim(code, " ") != ""
}

func (w *writer) link(t tag) {
	if !t.closing {
		w.resume()
		w.links = append(w.links, t.attrs["href"])
		w.add("[")
		return
	}
	href := ""
	if n := len(w.links); n > 0 {
		href, w.links = w.links[n-1], w.links[:n-1]
	}
	w.add("](", href, ")")
}

func (w *writer) blockTag(t tag) {
	open := !t.closing
	switch t.name {
	case "table":
		w.tableTag(open)
	case "p", "div":
		w.paragraph(open)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.headingTag(t)
	case "pre":
		w.fence(t)
	case "ul", "ol":
		w.list(t)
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
		w.cell(t)
	}
}

func (w *writer) tableTag(open bool) {
	if !open {
		w.table = nil
		w.add("\n")
		return
	}
	w.block()
	// The table of a list item needs a blank line and the indent of the item.
	if w.move && !w.itemOpen && len(w.lists) > 0 {
		w.add("\n")
	}
	w.table, w.itemOpen = &table{}, false
}

func (w *writer) paragraph(open bool) {
	switch {
	case open && w.itemOpen:
	case open && len(w.lists) > 0:
		w.newLine()
		if w.move {
			w.add("\n")
		}
		w.add(w.column(len(w.lists)))
	case open:
		w.block()
	case len(w.lists) == 0:
		w.add("\n\n")
	}
}

func (w *writer) headingTag(t tag) {
	if t.closing {
		w.add("\n\n")
		return
	}
	w.block()
	level, _ := strconv.Atoi(t.name[1:])
	w.add(strings.Repeat("#", level), " ")
}

func (w *writer) fence(t tag) {
	if t.closing {
		w.closeFence()
		return
	}
	// The fence of an item with no text yet goes after its marker. After a check box it is no fence.
	if !w.itemOpen || len(w.lists) == 0 || w.ends("] ") {
		w.block()
		w.add(w.column(len(w.lists)))
	}
	lang, ok := strings.CutPrefix(t.attrs["class"], "language-")
	if !ok {
		lang = ""
	}
	w.add("```", lang, "\n", w.column(len(w.lists)))
	w.pre, w.itemOpen = true, false
}

func (w *writer) closeFence() {
	w.pre = false
	w.out = bytes.TrimRight(w.out, " ")
	w.newLine()
	w.add(w.column(len(w.lists)), "```\n")
	// In a list, a blank line ends the list for html.
	if len(w.lists) == 0 {
		w.add("\n")
	}
}

func (w *writer) list(t tag) {
	if !t.closing {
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
}

// cell ends a table cell. Its start writes nothing.
func (w *writer) cell(t tag) {
	if !t.closing || w.table == nil {
		return
	}
	for w.ends(" ") && !w.ends("| ") {
		w.out = w.out[:len(w.out)-1]
	}
	w.add(" | ")
	w.table.cells++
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
	l.width = len(marker)
	if checked, ok := t.attrs["data-checked"]; ok {
		if checked == "true" {
			marker += "[x] "
		} else {
			marker += "[ ] "
		}
	}
	w.add(w.column(len(w.lists)-1), marker)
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
	body := trimAll(string(w.out[start:]))
	w.out = w.out[:start]
	w.add("> ", strings.ReplaceAll(body, "\n", "\n> "), "\n\n")
}

func (w *writer) tableRow(open bool) {
	switch {
	case w.table == nil:
	case open:
		w.rowIndent()
		w.add("| ")
		w.table.cells = 0
	default:
		for w.ends(" ") {
			w.out = w.out[:len(w.out)-1]
		}
		w.add("\n")
		if w.table.row == 0 {
			w.rowIndent()
			w.add("|", strings.Repeat(" --- |", max(1, w.table.cells)), "\n")
		}
		w.table.row++
	}
}

// rowIndent puts a table line in its list item.
func (w *writer) rowIndent() {
	if w.move && w.ends("\n") {
		w.add(w.column(len(w.lists)))
	}
}

// Swift looks for a blank run with no "\r\n" in it, then cuts each run.
var (
	blankRun   = regexp.MustCompile(`(?:^|[^\r\n])\n{3}|\r\n\n{3}`)
	blankLines = regexp.MustCompile(`\n{3,}`)
	// A line that starts a code fence, also after the marker of a list item.
	fenceRE = regexp.MustCompile("^([ >]*(?:(?:[-*+]|[0-9]+[.)]) +)?)```(.*)$")
)

func (w *writer) finish() string {
	lines := strings.Split(string(w.out), "\n")
	fence := -1 // the column of an open fence. Plane can have a fence as words, and Markdown reads it as code.
	for i, l := range lines {
		l, broken := strings.CutSuffix(strings.TrimRight(l, " "), hardBreak)
		l = strings.TrimRight(l, " ")
		var code bool
		fence, code = codeLine(l, fence)
		// A break at the end of a block shows nothing. A fence starts a block too.
		if broken && !code && !blankLine(l) && i+1 < len(lines) && !blankLine(lines[i+1]) {
			if _, opens := codeLine(lines[i+1], -1); !opens {
				l += "  "
			}
		}
		lines[i] = l
	}
	out := strings.Join(lines, "\n")
	for blankRun.MatchString(out) {
		out = blankLines.ReplaceAllString(out, "\n\n")
	}
	return trimAll(out)
}

func blankLine(line string) bool { return strings.Trim(line, " >"+hardBreak) == "" }

// codeLine tells if l is code, and gives the column of the fence that is open after l. -1: none.
func codeLine(l string, fence int) (int, bool) {
	// A fence of a list item ends with the item.
	if !blankLine(l) && len(l)-len(strings.TrimLeft(l, " ")) < fence {
		fence = -1
	}
	code := fence >= 0
	if m := fenceRE.FindStringSubmatch(l); m != nil {
		switch {
		case fence >= 0 && strings.TrimLeft(m[2], "` ") == "":
			fence = -1
		case fence < 0 && isInfo(m[2]):
			fence, code = len(m[1]), true
		}
	}
	return fence, code
}

// isInfo tells if the text after three backticks starts a fence. With a backtick after them, the line is inline code.
func isInfo(rest string) bool { return !strings.Contains(strings.TrimLeft(rest, "`"), "`") }

// fenceInfo gives the info of a line that starts a code fence.
func fenceInfo(line string) (string, bool) {
	info, ok := strings.CutPrefix(line, "```")
	return info, ok && isInfo(info)
}

// html turns Markdown into the editor HTML of Plane.
func html(markdown string) string {
	return blocks(strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n"))
}

func trim(s string) string { return strings.TrimFunc(s, isSpace) }

var separatorRE = regexp.MustCompile(`^:?-+:?$`)

func blocks(lines []string) string {
	var out strings.Builder
	for i := 0; i < len(lines); {
		if trim(lines[i]) == "" {
			i++
			continue
		}
		i = writeBlock(&out, lines, i)
	}
	return out.String()
}

// writeBlock writes the block that starts on lines[i], and gives the line after it.
func writeBlock(out *strings.Builder, lines []string, i int) int {
	line := lines[i]
	trimmed := trim(line)
	if info, ok := fenceInfo(trimmed); ok {
		code, end := codeBlock(lines, i, info, 0)
		out.WriteString(code)
		return end + 1
	}
	if level, text, ok := heading(trimmed); ok {
		h := "h" + strconv.Itoa(level)
		out.WriteString("<" + h + ">" + inline(text) + "</" + h + ">")
		return i + 1
	}
	if len(trimmed) >= 3 && (strings.Trim(trimmed, "-") == "" || strings.Trim(trimmed, "*") == "") {
		out.WriteString("<hr>")
		return i + 1
	}
	if strings.HasPrefix(trimmed, ">") {
		return writeQuoted(out, lines, i)
	}
	if head := cells(line); head != nil && i+1 < len(lines) && separates(cells(lines[i+1]), len(head)) {
		rows := [][]string{head}
		for i += 2; i < len(lines) && cells(lines[i]) != nil; i++ {
			rows = append(rows, cells(lines[i]))
		}
		writeTable(out, rows)
		return i
	}
	if _, ok := parseListLine(line); ok {
		items, end := listLines(lines, i)
		writeList(out, items)
		return end
	}
	return writeParagraph(out, lines, i)
}

func writeQuoted(out *strings.Builder, lines []string, i int) int {
	var quoted []string
	for ; i < len(lines) && strings.HasPrefix(trim(lines[i]), ">"); i++ {
		quoted = append(quoted, strings.TrimPrefix(trim(lines[i])[1:], " "))
	}
	out.WriteString("<blockquote>" + blocks(quoted) + "</blockquote>")
	return i
}

// listLines reads the list that starts on lines[i], with the lines that are deeper. It gives the line after it.
func listLines(lines []string, i int) ([]listLine, int) {
	var items []listLine
	for ; i < len(lines); i++ {
		if item, ok := parseListLine(lines[i]); ok {
			if info, fenced := fenceInfo(item.text); fenced {
				item.after, i = codeBlock(lines, i, info, len(lines[i])-len(item.text))
				item.text = ""
			}
			items = append(items, item)
			continue
		}
		t := trim(lines[i])
		if t == "" || !strings.HasPrefix(lines[i], " ") {
			break
		}
		last := &items[len(items)-1]
		if info, fenced := fenceInfo(t); fenced {
			var code string
			code, i = codeBlock(lines, i, info, strings.Index(lines[i], "```"))
			last.after += code
		} else if last.after != "" {
			last.after += "<p>" + inline(t) + "</p>"
		} else {
			last.text += "\n" + t
		}
	}
	return items, i
}

func writeParagraph(out *strings.Builder, lines []string, i int) int {
	var para []string
	for ; i < len(lines); i++ {
		t := trim(lines[i])
		_, _, isHeading := heading(t)
		_, isItem := parseListLine(lines[i])
		_, fenced := fenceInfo(t)
		if t == "" || fenced || strings.HasPrefix(t, ">") || isHeading || isItem {
			break
		}
		para = append(para, inline(t))
	}
	out.WriteString("<p>" + strings.Join(para, "<br>") + "</p>")
	return i
}

// codeBlock reads the fenced code whose fence is on lines[i], at the column of a list item. It gives the HTML and the
// line of the closing fence.
func codeBlock(lines []string, i int, info string, column int) (string, int) {
	var code []string
	for i++; i < len(lines) && !strings.HasPrefix(trim(lines[i]), "```"); i++ {
		spaces := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
		code = append(code, lines[i][min(column, spaces):])
	}
	class := ""
	if lang := trim(info); lang != "" {
		class = ` class="language-` + escape(lang) + `"`
	}
	return "<pre><code" + class + ">" + escape(strings.Join(code, "\n")) + "</code></pre>", i
}

// cells gives the cells of a table row such as "| a | b |", else nil. A "\|" stays in its cell.
func cells(line string) []string {
	t, ok := strings.CutPrefix(trim(line), "|")
	if !ok {
		return nil
	}
	if !strings.HasSuffix(t, `\|`) {
		t = strings.TrimSuffix(t, "|")
	}
	out := strings.Split(strings.ReplaceAll(t, `\|`, "\x02"), "|")
	for i, c := range out {
		out[i] = trim(strings.ReplaceAll(c, "\x02", "|"))
	}
	return out
}

func separates(row []string, width int) bool {
	return len(row) == width && !slices.ContainsFunc(row, func(c string) bool { return !separatorRE.MatchString(c) })
}

// writeTable makes the first row the head. Each row gets the width of the head.
func writeTable(out *strings.Builder, rows [][]string) {
	out.WriteString("<table><tbody>")
	tag := "th"
	for _, row := range rows {
		out.WriteString("<tr>")
		for n := range rows[0] {
			cell := ""
			if n < len(row) {
				cell = inline(row[n])
			}
			out.WriteString("<" + tag + "><p>" + cell + "</p></" + tag + ">")
		}
		out.WriteString("</tr>")
		tag = "td"
	}
	out.WriteString("</tbody></table>")
}

func heading(s string) (level int, text string, ok bool) {
	rest := strings.TrimLeft(s, "#")
	level = len(s) - len(rest)
	text, ok = strings.CutPrefix(rest, " ")
	return level, text, ok && level >= 1 && level <= 6
}

type listLine struct {
	indent  int
	ordered bool
	checked string // "true" or "false" for a task, else ""
	text    string
	after   string // the HTML below the text
}

var listRE = regexp.MustCompile(`^([ \t]*)(?:[-*+]|(\p{N}{1,9})[.)]) (.*)$`)

func parseListLine(line string) (listLine, bool) {
	m := listRE.FindStringSubmatch(line)
	if m == nil {
		return listLine{}, false
	}
	l := listLine{indent: len(m[1]) + 3*strings.Count(m[1], "\t"), ordered: m[2] != "", text: m[3]}
	for box, checked := range map[string]string{"[ ] ": "false", "[x] ": "true", "[X] ": "true"} {
		if rest, ok := strings.CutPrefix(l.text, box); ok && !l.ordered {
			l.checked, l.text = checked, rest
			break
		}
	}
	return l, true
}

// writeList puts the items that are deeper than the first one into the item above them.
func writeList(out *strings.Builder, items []listLine) {
	var level []int // the items of this level
	for i := 0; i < len(items); {
		level = append(level, i)
		for i++; i < len(items) && items[i].indent > items[0].indent; i++ {
		}
	}
	tasks := !slices.ContainsFunc(level, func(i int) bool { return items[i].checked == "" })
	open, end := "<ul>", "</ul>"
	switch {
	case tasks:
		open = `<ul data-type="taskList">`
	case items[0].ordered:
		open, end = "<ol>", "</ol>"
	}
	out.WriteString(open)
	for n, i := range level {
		next := len(items)
		if n+1 < len(level) {
			next = level[n+1]
		}
		if tasks {
			out.WriteString(`<li data-type="taskItem" data-checked="` + items[i].checked + `"><p>`)
		} else {
			out.WriteString("<li><p>")
		}
		for k, part := range strings.Split(items[i].text, "\n") {
			if k > 0 {
				out.WriteString("<br>")
			}
			out.WriteString(inline(part))
		}
		out.WriteString("</p>" + items[i].after)
		if i+1 < next {
			writeList(out, items[i+1:next])
		}
		out.WriteString("</li>")
	}
	out.WriteString(end)
}

// These are \s and . of Swift. Go has no look-around: (X|X.*?X) is a text with no space at its ends.
const (
	lineEnds = `\n\v\f\r\x{85}\x{2028}\x{2029}`
	spaces   = `\s\v\x{85}\p{Z}`
	solid    = `[^` + spaces + `]`
	wrapped  = `(` + solid + `|` + solid + `[^` + lineEnds + `]*?` + solid + `)`
)

var inlineRules = []struct { //nolint:gochecknoglobals // a fixed table that no code changes
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`!\[[^\]]*\]\(([0-9a-fA-F]{8}-[0-9a-fA-F-]{27})\)`), `<image-component src="${1}"></image-component>`},
	{regexp.MustCompile(`!\[([^\]]*)\]\(([^)` + spaces + `]+)\)`), `<img src="${2}" alt="${1}">`},
	{regexp.MustCompile(`\[([^\]]+)\]\(([^)` + spaces + `]+)\)`), `<a href="${2}">${1}</a>`},
	{regexp.MustCompile(`\*\*` + wrapped + `\*\*|__` + wrapped + `__`), `<strong>${1}${2}</strong>`},
	{regexp.MustCompile(`~~` + wrapped + `~~`), `<s>${1}</s>`},
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;") //nolint:gochecknoglobals // a fixed table that no code changes

func escape(s string) string { return escaper.Replace(s) }

// ReplaceCode puts the result of f in the place of each inline code of a line of Markdown. span is the code with its
// marks, and code is its text. A run of backticks closes only with a run of the same length, else it is text.
func ReplaceCode(line string, f func(span, code string) string) string {
	var out strings.Builder
	for {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			return out.String() + line
		}
		mark := ticks(line[start:])
		end := start + mark
		for {
			next := strings.IndexByte(line[end:], '`')
			if next < 0 { // no partner
				out.WriteString(line[:start+mark])
				line = line[start+mark:]
				break
			}
			end += next
			n := ticks(line[end:])
			end += n
			if n != mark {
				continue
			}
			code := line[start+mark : end-mark]
			// The spaces of "` a `" stay: the writer gives this form for a code with no backtick, as PlaneMarkup.swift does.
			if padded(code) && (mark > 1 || strings.Contains(code, "`")) {
				code = code[1 : len(code)-1]
			}
			out.WriteString(line[:start] + f(line[start:end], code))
			line = line[end:]
			break
		}
	}
}

// ticks counts the backticks at the start of s.
func ticks(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }

// inline takes the code spans out first, so their text keeps its * and _.
func inline(text string) string {
	var codes []string // pairs of a mark and its code span
	text = ReplaceCode(text, func(_, code string) string {
		mark := "\x01" + strconv.Itoa(len(codes)) + "\x01"
		codes = append(codes, mark, "<code>"+escape(code)+"</code>")
		return mark
	})
	out := escape(text)
	for _, rule := range inlineRules {
		out = rule.re.ReplaceAllString(out, rule.to)
	}
	return strings.NewReplacer(codes...).Replace(italic(out))
}

// wordRune is \w of the Swift expression, and "*".
func wordRune(r rune) bool {
	return r == '*' || r == '\u200c' || r == '\u200d' || unicode.In(r, unicode.L, unicode.M, unicode.Nd, unicode.Nl, unicode.Pc, unicode.Other_Alphabetic)
}

func isLineEnd(r rune) bool { return r >= '\n' && r <= '\r' || r == 0x85 || r == 0x2028 || r == 0x2029 }

// italic finds "_x_" and "*x*" with no word on the outer side of a mark and no space on the inner side.
func italic(s string) string {
	var out strings.Builder
	done := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '*' && s[i] != '_' {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(s[:i])
		first, size := utf8.DecodeRuneInString(s[i+1:])
		if i > 0 && wordRune(before) || size == 0 || unicode.IsSpace(first) {
			continue
		}
		end := len(s) // the text does not go over the end of a line
		if n := strings.IndexFunc(s[i+1:], isLineEnd); n >= 0 {
			end = i + 1 + n
		}
		for j := i + 1 + size; j < end; j++ {
			if s[j] != s[i] {
				continue
			}
			last, _ := utf8.DecodeLastRuneInString(s[:j])
			after, more := utf8.DecodeRuneInString(s[j+1:])
			if unicode.IsSpace(last) || more > 0 && wordRune(after) {
				continue
			}
			out.WriteString(s[done:i] + "<em>" + s[i+1:j] + "</em>")
			done, i = j+1, j
			break
		}
	}
	out.WriteString(s[done:])
	return out.String()
}
