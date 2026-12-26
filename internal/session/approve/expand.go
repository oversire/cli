package approve

import (
	"maps"
	"slices"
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
		if first && !quoted && (v == "~" || strings.HasPrefix(v, "~/")) {
			a.variable(e, "HOME")
			v = v[1:]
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
	a.variable(e, p.Param.Value)
}

// variable adds the value of a variable to a word.
func (a *analyzer) variable(e *expansion, name string) {
	v, ok := a.lookup(name)
	if !ok {
		e.unknown = append(e.unknown, "$"+name)
		v = unknownPart
	}
	e.text += v
}

func (a *analyzer) lookup(name string) (string, bool) {
	if v, ok := a.vars[name]; ok {
		return v, !strings.Contains(v, unknownPart)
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

// let reads a let. A quoted expression can set each variable.
func (a *analyzer) let(c *syntax.LetClause) {
	for _, x := range c.Exprs {
		if w, ok := x.(*syntax.Word); ok && w.Lit() == "" {
			a.unsure("arithmetic")
		}
	}
	a.scan(c)
}

// sideEffect marks the variable that arithmetic or ${x:=y} sets.
func (a *analyzer) sideEffect(n syntax.Node) {
	switch p := n.(type) {
	case *syntax.ParamExp:
		switch {
		case p.Exp == nil || p.Exp.Op != syntax.AssignUnset && p.Exp.Op != syntax.AssignUnsetOrNull:
		case p.Excl:
			a.unsure("indirect assignment")
		default:
			a.vars[p.Param.Value] = unknownPart
		}
	case *syntax.BinaryArithm:
		if p.Op == syntax.Assgn || p.Op >= syntax.AddAssgn && p.Op <= syntax.PowAssgn {
			a.arithmSet(p.X)
		}
	case *syntax.UnaryArithm:
		if p.Op == syntax.Inc || p.Op == syntax.Dec {
			a.arithmSet(p.X)
		}
	}
}

// arithmSet marks the target of an arithmetic assignment: name or name[i].
func (a *analyzer) arithmSet(x syntax.ArithmExpr) {
	name := ""
	if w, ok := x.(*syntax.Word); ok && len(w.Parts) == 1 {
		switch p := w.Parts[0].(type) {
		case *syntax.Lit:
			name = p.Value
		case *syntax.ParamExp:
			if p.Index != nil {
				name = p.Param.Value
			}
		}
	}
	if name == "" {
		a.unsure("arithmetic")
		return
	}
	a.vars[name] = unknownPart
}

// drop removes a variable from the environment, as unset, export -n and declare +x do.
func (a *analyzer) drop(name string) {
	a.vars[name], a.exported[name] = unknownPart, false
}

// writes marks the variables that a builtin sets or unsets.
func (a *analyzer) writes(prog string, args []string) {
	callback := func(x string) bool { return strings.HasPrefix(x, "-") && strings.Contains(x, "C") }
	if (prog == "mapfile" || prog == "readarray") && slices.ContainsFunc(args, callback) {
		a.unsure(prog + " -C")
	}
	for _, name := range written(prog, args) {
		name, _, _ = strings.Cut(name, "[")
		name, _, _ = strings.Cut(name, "?") // zsh: read "name?prompt"
		switch {
		case strings.Contains(name, unknownPart):
			a.unsure(prog)
		case !syntax.ValidName(name):
		case prog == "unset":
			a.drop(name)
		default:
			a.vars[name] = unknownPart
		}
	}
}

// written gives the words of a builtin that can name a variable that it writes.
func written(prog string, args []string) []string {
	switch prog {
	case "printf", "print": // only -v writes; print is zsh
		if len(args) == 0 || !strings.HasPrefix(args[0], "-v") {
			return nil
		}
		if name := args[0][2:]; name != "" {
			return []string{name}
		}
		return args[1:min(2, len(args))]
	case "wait": // wait -p name
		for i := 0; i+1 < len(args); i++ {
			if strings.HasPrefix(args[i], "-") && strings.HasSuffix(args[i], "p") {
				return args[i+1 : i+2]
			}
		}
		return nil
	case "getopts": // getopts options name
		return append(slices.Clone(args[min(1, len(args)):min(2, len(args))]), "OPTARG", "OPTIND")
	}
	var names []string
	for _, x := range args {
		if strings.HasPrefix(x, "-") {
			_, x, _ = strings.Cut(x, "a") // read -aname
		}
		names = append(names, x)
	}
	switch prog {
	case "read":
		names = append(names, "REPLY")
	case "mapfile", "readarray":
		names = append(names, "MAPFILE")
	}
	return names
}

// childVars gives the variables of a new shell: the exported ones and those of the call.
func (a *analyzer) childVars(prefix map[string]string) map[string]string {
	vars := map[string]string{}
	for name, v := range a.vars {
		// The session exports HOME and TMPDIR, so their new values go to the new shell.
		inherited := name == "HOME" && a.env.Home != "" || name == "TMPDIR" && a.env.TmpDir != ""
		switch on, said := a.exported[name]; {
		case said && !on:
			vars[name] = unknownPart
		case on || inherited:
			vars[name] = v
		}
	}
	maps.Copy(vars, prefix)
	delete(vars, "PWD") // a new shell sets PWD itself
	return vars
}
