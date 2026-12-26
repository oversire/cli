// Package shellcmd reads shell command lines for the PreToolUse Gates and tells what kind of command they run.
package shellcmd

import (
	"regexp"
	"strings"
)

// VerifyEscape is the env prefix that lets a test or build command run with no Verify.
const VerifyEscape = "OVERSIRE_VERIFY=off"

// Word is one shell word with its quotes removed.
type Word struct {
	Text   string
	Quoted bool
}

var (
	redirectOp = regexp.MustCompile(`^[0-9]*(>>?|<|&>>?|>&|<&)`)
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// Command is one simple command of a line.
type Command struct {
	Words []Word
	// End is the operator after the command: "|", "||", "&&", "&", ";", "\n", "(", ")" or "" at the end of the line.
	// "(" is the start of a substitution in the command. The last command of a group has the operator after the group.
	End   string
	Depth int // the number of groups and substitutions around the command
}

// Split cuts a command line into simple commands. It reads quotes, comments and heredocs.
// ok is false when the line does not parse, for example with an open quote.
func Split(s string) (cmds [][]Word, ok bool) {
	list, ok := List(s)
	for _, c := range list {
		cmds = append(cmds, c.Words)
	}
	return cmds, ok
}

// List is Split with the operators.
func List(s string) (cmds []Command, ok bool) {
	l := &lexer{r: []rune(s)}
	for i := 0; i < len(l.r); i++ {
		if i, ok = l.read(i); !ok {
			return nil, false
		}
	}
	l.endCommand("")
	return l.cmds, true
}

// lexer holds the state of List.
type lexer struct {
	r                            []rune
	cmds                         []Command
	cur                          []Word
	buf                          strings.Builder
	has, quoted, wantDelim, tick bool
	depth                        int
	pending                      []string // the delimiters of the heredocs of this line
}

// read reads the text at i and gives the index of its last rune. ok is false for an open quote.
func (l *lexer) read(i int) (end int, ok bool) {
	switch c := l.r[i]; c {
	case '\'':
		return l.single(i)
	case '"':
		return l.double(i)
	case '\\':
		if i+1 < len(l.r) && l.r[i+1] != '\n' {
			l.add(l.r[i+1])
		}
		i++
	case ' ', '\t':
		l.endWord()
	case '#':
		if l.has {
			l.add(c)
			break
		}
		for i+1 < len(l.r) && l.r[i+1] != '\n' {
			i++
		}
	case '\n':
		l.endCommand("\n")
		if len(l.pending) > 0 {
			i = skipHeredocs(l.r, i+1, l.pending) - 1
			l.pending = nil
		}
	default:
		return l.operator(i), true
	}
	return i, true
}

func (l *lexer) single(i int) (end int, ok bool) {
	j := i + 1
	for j < len(l.r) && l.r[j] != '\'' {
		j++
	}
	if j == len(l.r) {
		return 0, false
	}
	l.buf.WriteString(string(l.r[i+1 : j]))
	l.has, l.quoted = true, true
	return j, true
}

func (l *lexer) double(i int) (end int, ok bool) {
	j := i + 1
	for ; j < len(l.r) && l.r[j] != '"'; j++ {
		if l.r[j] == '\\' && j+1 < len(l.r) && strings.ContainsRune("$`\"\\", l.r[j+1]) {
			j++
		}
		l.buf.WriteRune(l.r[j])
	}
	if j == len(l.r) {
		return 0, false
	}
	l.has, l.quoted = true, true
	return j, true
}

// operator reads an operator, or else a rune of a word. It gives the index of the last rune.
func (l *lexer) operator(i int) int {
	c, next := l.r[i], rune(0)
	if i+1 < len(l.r) {
		next = l.r[i+1]
	}
	switch {
	case c == '|' && next == '|':
		l.endCommand("||")
		return i + 1
	case c == '|':
		l.endCommand("|")
		if next == '&' {
			return i + 1
		}
	case c == ';' || c == '(' || c == ')':
		l.endCommand(string(c))
	case c == '`':
		if l.tick = !l.tick; l.tick {
			l.endCommand("(")
		} else {
			l.endCommand(")")
		}
	case c == '$' && next == '(':
		l.endCommand("(")
		return i + 1
	case c == '&':
		return l.ampersand(i, next)
	default:
		l.add(c)
	}
	return i
}

// ampersand reads "&", "&&" or the "&" of a redirection.
func (l *lexer) ampersand(i int, next rune) int {
	prev := l.buf.String()
	switch {
	case l.has && (strings.HasSuffix(prev, ">") || strings.HasSuffix(prev, "<")) || next == '>':
		l.add('&')
	case next == '&':
		l.endCommand("&&")
		return i + 1
	default:
		l.endCommand("&")
	}
	return i
}

func (l *lexer) add(c rune) {
	l.buf.WriteRune(c)
	l.has = true
}

func (l *lexer) endWord() {
	if !l.has {
		return
	}
	t := l.buf.String()
	switch {
	case l.wantDelim:
		l.pending, l.wantDelim = append(l.pending, t), false
	case strings.HasPrefix(t, "<<") && !strings.HasPrefix(t, "<<<"):
		if d := strings.TrimPrefix(strings.TrimPrefix(t, "<<"), "-"); d != "" {
			l.pending = append(l.pending, d)
		} else {
			l.wantDelim = true
		}
	}
	l.cur = append(l.cur, Word{t, l.quoted})
	l.buf.Reset()
	l.has, l.quoted = false, false
}

func (l *lexer) endCommand(op string) {
	l.endWord()
	if len(l.cur) > 0 {
		l.cmds = append(l.cmds, Command{l.cur, op, l.depth})
	} else if n := len(l.cmds); n > 0 && l.cmds[n-1].End == ")" && op != "" {
		l.cmds[n-1].End = op
	}
	l.cur = nil
	switch op {
	case "(":
		l.depth++
	case ")":
		l.depth--
	}
}

// skipHeredocs gives the index after the bodies of the heredocs that start at from.
func skipHeredocs(r []rune, from int, delims []string) int {
	i := from
	for _, d := range delims {
		for i < len(r) {
			j := i
			for j < len(r) && r[j] != '\n' {
				j++
			}
			line := strings.TrimLeft(string(r[i:j]), "\t")
			i = min(j+1, len(r))
			if line == d {
				break
			}
		}
	}
	return i
}

// WithoutRedirects drops the redirections and their targets.
func WithoutRedirects(w []Word) []Word {
	var out []Word
	for i := 0; i < len(w); i++ {
		if m := redirectOp.FindString(w[i].Text); !w[i].Quoted && m != "" {
			if m == w[i].Text {
				i++
			}
			continue
		}
		out = append(out, w[i])
	}
	return out
}

// Program skips assignments, keywords and wrappers (with their flags) at the start of a simple command.
// prog starts at the program word. escaped is true when a word equals escape.
func Program(w []Word, escape string) (prog []Word, escaped bool) {
	for len(w) > 0 {
		t := w[0].Text
		switch {
		case t == escape:
			return nil, true
		case assignment.MatchString(t) || keyword(t):
			w = w[1:]
		case wrapper(t) && !w[0].Quoted:
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0].Text, "-") {
				w = w[1:]
			}
		default:
			return w, false
		}
	}
	return nil, false
}

func keyword(t string) bool {
	switch t {
	case "if", "then", "else", "elif", "do", "while", "until", "!", "{":
		return true
	}
	return false
}

// wrapper tells if the program runs the command of its arguments.
func wrapper(t string) bool {
	switch t {
	case "env", "command", "exec", "time", "nohup":
		return true
	}
	return false
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Quote quotes a word for a shell when it needs it.
func Quote(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
