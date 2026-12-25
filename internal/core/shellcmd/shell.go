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
	keywords   = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "!": true, "{": true}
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
	r := []rune(s)
	var cur []Word
	var buf strings.Builder
	var has, quoted, wantDelim, tick bool
	depth := 0
	var pending []string
	flushWord := func() {
		if !has {
			return
		}
		t := buf.String()
		switch {
		case wantDelim:
			pending, wantDelim = append(pending, t), false
		case strings.HasPrefix(t, "<<") && !strings.HasPrefix(t, "<<<"):
			if d := strings.TrimPrefix(strings.TrimPrefix(t, "<<"), "-"); d != "" {
				pending = append(pending, d)
			} else {
				wantDelim = true
			}
		}
		cur = append(cur, Word{t, quoted})
		buf.Reset()
		has, quoted = false, false
	}
	flushCmd := func(op string) {
		flushWord()
		if len(cur) > 0 {
			cmds = append(cmds, Command{cur, op, depth})
		} else if n := len(cmds); n > 0 && cmds[n-1].End == ")" && op != "" {
			cmds[n-1].End = op
		}
		cur = nil
		switch op {
		case "(":
			depth++
		case ")":
			depth--
		}
	}
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '\'':
			j := i + 1
			for j < len(r) && r[j] != '\'' {
				j++
			}
			if j == len(r) {
				return nil, false
			}
			buf.WriteString(string(r[i+1 : j]))
			has, quoted, i = true, true, j
		case c == '"':
			j := i + 1
			for ; j < len(r) && r[j] != '"'; j++ {
				if r[j] == '\\' && j+1 < len(r) && strings.ContainsRune("$`\"\\", r[j+1]) {
					j++
				}
				buf.WriteRune(r[j])
			}
			if j == len(r) {
				return nil, false
			}
			has, quoted, i = true, true, j
		case c == '\\':
			if i+1 < len(r) && r[i+1] != '\n' {
				buf.WriteRune(r[i+1])
				has = true
			}
			i++
		case c == ' ' || c == '\t':
			flushWord()
		case c == '#' && !has:
			for i+1 < len(r) && r[i+1] != '\n' {
				i++
			}
		case c == '\n':
			flushCmd("\n")
			if len(pending) > 0 {
				i = skipHeredocs(r, i+1, pending) - 1
				pending = nil
			}
		case c == '|' && i+1 < len(r) && r[i+1] == '|':
			flushCmd("||")
			i++
		case c == '|':
			flushCmd("|")
			if i+1 < len(r) && r[i+1] == '&' {
				i++
			}
		case c == ';' || c == '(' || c == ')':
			flushCmd(string(c))
		case c == '`':
			if tick = !tick; tick {
				flushCmd("(")
			} else {
				flushCmd(")")
			}
		case c == '$' && i+1 < len(r) && r[i+1] == '(':
			flushCmd("(")
			i++
		case c == '&':
			prev := buf.String()
			if has && (strings.HasSuffix(prev, ">") || strings.HasSuffix(prev, "<")) || i+1 < len(r) && r[i+1] == '>' {
				buf.WriteRune(c)
				has = true
			} else if i+1 < len(r) && r[i+1] == '&' {
				flushCmd("&&")
				i++
			} else {
				flushCmd("&")
			}
		default:
			buf.WriteRune(c)
			has = true
		}
	}
	flushCmd("")
	return cmds, true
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

var wrappers = map[string]bool{"env": true, "command": true, "exec": true, "time": true, "nohup": true}

// Program skips assignments, keywords and wrappers (with their flags) at the start of a simple command.
// prog starts at the program word. escaped is true when a word equals escape.
func Program(w []Word, escape string) (prog []Word, escaped bool) {
	for len(w) > 0 {
		t := w[0].Text
		switch {
		case t == escape:
			return nil, true
		case assignment.MatchString(t) || keywords[t]:
			w = w[1:]
		case wrappers[t] && !w[0].Quoted:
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

var safeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Quote quotes a word for a shell when it needs it.
func Quote(s string) string {
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
