package approve

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// expansion is a word with its variables filled in. A part that the check cannot read is unknownPart.
type expansion struct {
	text    string
	unknown []string
}

// expand fills in a word. It also reads the commands in $( ) of the word.
func (a *analyzer) expand(w *syntax.Word) expansion {
	var e expansion
	for i, p := range w.Parts {
		a.part(&e, p, false, i == 0)
	}
	return e
}

func (a *analyzer) part(e *expansion, p syntax.WordPart, quoted, first bool) {
	switch p := p.(type) {
	case *syntax.Lit:
		v := p.Value
		if first && !quoted && (v == "~" || strings.HasPrefix(v, "~/")) && a.env.Home != "" {
			v = a.env.Home + v[1:]
		}
		e.text += unescape(v, quoted)
	case *syntax.SglQuoted:
		e.text += p.Value
	case *syntax.DblQuoted:
		for _, q := range p.Parts {
			a.part(e, q, true, false)
		}
	case *syntax.ParamExp:
		a.param(e, p)
	case *syntax.CmdSubst:
		a.cmdSubst(p)
		e.text += unknownPart
	case *syntax.ProcSubst:
		a.unsure("process substitution")
		e.text += unknownPart
	default:
		// ArithmExp, ExtGlob and the other parts.
		a.scan(p)
		e.text += unknownPart
	}
}

func (a *analyzer) param(e *expansion, p *syntax.ParamExp) {
	plain := p.Param != nil && !p.Excl && !p.Length && !p.Width && !p.IsSet && p.Index == nil && p.Slice == nil && p.Repl == nil && p.Exp == nil && p.Names == 0
	if !plain {
		a.scan(p)
		if p.Param != nil {
			e.unknown = append(e.unknown, "$"+p.Param.Value)
		}
		e.text += unknownPart
		return
	}
	name := p.Param.Value
	if v, ok := a.lookup(name); ok {
		e.text += v
		return
	}
	e.unknown = append(e.unknown, "$"+name)
	e.text += unknownPart
}

func (a *analyzer) lookup(name string) (string, bool) {
	if v, ok := a.vars[name]; ok {
		return v, true
	}
	switch name {
	case "HOME":
		return a.env.Home, a.env.Home != ""
	case "TMPDIR":
		return a.env.TmpDir, a.env.TmpDir != ""
	case "PWD":
		return a.dir, a.dir != ""
	}
	return "", false
}

// unescape removes the backslashes of a literal.
func unescape(s string, quoted bool) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '\n' {
				i++
				continue
			}
			if !quoted || strings.IndexByte("$`\"\\", next) >= 0 {
				i++
				b.WriteByte(s[i])
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
