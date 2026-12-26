// Package accountimport reads wrapper scripts and makes defined accounts and agents from them.
// A secret value stays in Values and goes to the home secret store. No plan, error or log line holds one.
package accountimport

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxScript is the largest file that the import reads.
const maxScript = 64 << 10

type kind int

const (
	notScript   kind = iota // not a shell text file: ignore
	notWrapper              // a shell script that does not start a known harness: ignore
	unsupported             // a wrapper that the parser does not take: show it as skipped
	wrapper
)

type envVar struct{ Key, Value string }

// parsed is a wrapper script. Env keeps the order of the file; a later line of the same key wins.
type parsed struct {
	Harness string
	Env     []envVar
}

// result is the outcome of parseScript. Reason never holds text of the script, only a line number and a kind of line.
type result struct {
	Kind    kind
	Reason  string
	Harness string // a harness that the text names, for an unsupported script
	Script  parsed
}

var (
	shebang = regexp.MustCompile(`^#![ \t]*(/usr/bin/env[ \t]+)?(/[A-Za-z0-9_./-]*/)?(sh|bash|zsh)[ \t]*$`)
	keyRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	bareRE  = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=-]*$`)
)

// reader collects the lines of one script.
type reader struct {
	harnesses         []string
	env               []envVar
	bad               string
	execed, otherExec bool
	mention, harness  string
}

func (r *reader) flag(n int, what string) {
	if r.bad == "" {
		r.bad = fmt.Sprintf("Line %d %s.", n, what)
	}
}

// read takes line n, with no space around it.
func (r *reader) read(n int, line string) {
	if line == "" || strings.HasPrefix(line, "#") {
		return
	}
	if r.mention == "" {
		r.mention = mentionOf(line, r.harnesses)
	}
	switch {
	case r.execed:
		r.flag(n, "is after the exec line")
	case isSet(line):
	case strings.HasPrefix(line, "exec ") || isHarnessWord(firstWord(line), r.harnesses):
		r.exec(n, line)
	default:
		k, v, why := parseAssign(line)
		if why != "" {
			r.flag(n, why)
			return
		}
		r.env = append(r.env, envVar{k, v})
	}
}

func (r *reader) exec(n int, line string) {
	switch h, other := parseExec(line, r.harnesses); {
	case h != "":
		r.harness, r.execed = h, true
	case other:
		r.otherExec = true
	default:
		r.flag(n, "has an exec line with more than the program and its arguments")
	}
}

func (r *reader) result() result {
	switch {
	case r.otherExec:
		return result{Kind: notWrapper}
	case r.bad != "" && r.mention == "":
		return result{Kind: notScript}
	case r.bad != "":
		return result{Kind: unsupported, Reason: r.bad, Harness: r.mention}
	case !r.execed:
		return result{Kind: notWrapper}
	}
	last := map[string]int{}
	for i, e := range r.env {
		last[e.Key] = i
	}
	var out []envVar
	for i, e := range r.env {
		if last[e.Key] == i {
			out = append(out, e)
		}
	}
	return result{Kind: wrapper, Script: parsed{Harness: r.harness, Env: out}}
}

// parseScript reads one file. harnesses are the known harness names.
func parseScript(data []byte, harnesses []string) result {
	if len(data) > maxScript || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return result{Kind: notScript}
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r", ""), "\n")
	if !shebang.MatchString(strings.TrimSpace(lines[0])) {
		return result{Kind: notScript}
	}
	r := &reader{harnesses: harnesses}
	for i, raw := range lines[1:] {
		r.read(i+2, strings.TrimSpace(raw))
	}
	return r.result()
}

func firstWord(line string) string {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

func isHarnessWord(w string, harnesses []string) bool {
	if strings.ContainsAny(w, "='\"$") {
		return false
	}
	return harnessOf(w, harnesses) != ""
}

// harnessOf gives the harness that the program path names, or "".
func harnessOf(prog string, harnesses []string) string {
	base := filepath.Base(strings.ReplaceAll(prog, `\`, "/"))
	for _, h := range harnesses {
		if base == h {
			return h
		}
	}
	return ""
}

// mentionOf gives a harness that the line runs as a command word.
func mentionOf(line string, harnesses []string) string {
	for _, h := range harnesses {
		re := regexp.MustCompile(`(^|[\s;&|(/` + "`" + `])` + regexp.QuoteMeta(h) + `([\s;&|)` + "`" + `]|$)`)
		if re.MatchString(line) {
			return h
		}
	}
	return ""
}

// isSet tells a set line that has only options, such as set -euo pipefail.
func isSet(line string) bool {
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "set" {
		return false
	}
	prevO := false
	for _, w := range f[1:] {
		switch {
		case prevO:
			prevO = false
		case len(w) > 1 && (w[0] == '-' || w[0] == '+') && strings.HasSuffix(w, "o") && !strings.ContainsAny(w, "$`'\"=;|&"):
			prevO = true
		case len(w) > 1 && (w[0] == '-' || w[0] == '+') && !strings.ContainsAny(w, "$`'\"=;|&"):
		default:
			return false
		}
	}
	return !prevO
}

// parseExec reads `exec PROG "$@"` or `PROG "$@"`. It gives the harness name. other is true when PROG is not a harness.
func parseExec(line string, harnesses []string) (harness string, other bool) {
	f := strings.Fields(strings.TrimPrefix(line, "exec"))
	if len(f) == 0 {
		return "", false
	}
	h := ""
	if !strings.ContainsAny(f[0], "$`'\"") {
		h = harnessOf(f[0], harnesses)
	}
	switch {
	case h == "":
		return "", true
	case len(f) != 2 || (f[1] != `"$@"` && f[1] != "$@"):
		return "", false
	}
	return h, false
}

// parseAssign reads `export KEY=VALUE` or `KEY=VALUE`. why is a short reason that has no text of the line.
func parseAssign(line string) (key, value, why string) {
	switch {
	case strings.Contains(line, "$(") || strings.Contains(line, "`"):
		return "", "", "has a command substitution"
	}
	w := firstWord(line)
	switch w {
	case "if", "for", "while", "case", "until", "then", "fi", "do", "done", "function":
		return "", "", "has a control flow word"
	case "source", ".":
		return "", "", "sources another file"
	}
	body := strings.TrimSpace(strings.TrimPrefix(line, "export "))
	k, v, found := strings.Cut(body, "=")
	if !found || !keyRE.MatchString(k) {
		if strings.Contains(line, "|") {
			return "", "", "has a pipe"
		}
		return "", "", "is not a plain export or exec line"
	}
	val, ok := parseValue(v)
	if !ok {
		if strings.Contains(v, "$") {
			return "", "", "has a variable in a value"
		}
		return "", "", "has a value that the import does not read"
	}
	return k, val, ""
}

// parseValue reads a single-quoted, double-quoted or plain value.
func parseValue(s string) (string, bool) {
	switch {
	case len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'':
		in := s[1 : len(s)-1]
		return in, !strings.Contains(in, "'")
	case len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"':
		in := s[1 : len(s)-1]
		return in, !strings.ContainsAny(in, "\"$`\\")
	}
	return s, bareRE.MatchString(s)
}
