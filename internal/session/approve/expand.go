package approve

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/session"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// expansion is a word with its variables filled in. A part that the check cannot read is unknownPart.
type expansion struct {
	text    string
	unknown []string
	whole   bool // the shell does not split this word
}

// expand fills in a word that the shell splits, such as an argument. It also reads the commands in $( )
// of the word.
func (a *analyzer) expand(w *syntax.Word) expansion { return a.fill(w, expansion{}) }

// words gives the words that the shell makes from ws, such as the arguments of a command.
func (a *analyzer) words(ws ...*syntax.Word) (out []expansion) {
	for _, w := range ws {
		made := a.braces(w)
		var es []expansion
		for _, x := range made {
			if e := a.expand(x); e.text != "" || quoted(x) { // the shell removes an empty word with no quotes
				es = append(es, e)
			}
		}
		// sh and dash can keep the braces as text, so the words are not sure.
		if a.posix && len(made) > 1 {
			if slices.ContainsFunc(es, func(e expansion) bool { return SecretPath(e.text) }) {
				a.group(session.GroupSecrets)
			}
			es = []expansion{{text: splitPart, unknown: []string{"braces"}}}
		}
		out = append(out, es...)
	}
	return out
}

// braces gives the words that bash and zsh make from the braces of w.
func (a *analyzer) braces(w *syntax.Word) []*syntax.Word {
	split := *w
	if !syntax.SplitBraces(&split) {
		return []*syntax.Word{w}
	}
	var out []*syntax.Word
	for x, err := range expand.BracesSeq(nil, &split) {
		if err != nil || len(out) == maxBraces {
			a.unsure("braces")
			break
		}
		x.Parts = a.join(x.Parts)
		out = append(out, x)
	}
	return out
}

// join joins the literals that a brace expansion gives, as the shell reads them.
func (a *analyzer) join(parts []syntax.WordPart) (out []syntax.WordPart) {
	for _, p := range parts {
		if lit, ok := p.(*syntax.Lit); ok && len(out) > 0 {
			switch prev := out[len(out)-1].(type) {
			case *syntax.Lit:
				out[len(out)-1] = &syntax.Lit{Value: prev.Value + lit.Value}
				continue
			case *syntax.ParamExp:
				// bash reads $a{x,y} as $ax and $ay. zsh does not.
				if prev.Short && syntax.ValidName(prev.Param.Value+lit.Value[:min(1, len(lit.Value))]) {
					a.unsure("braces")
				}
			}
		}
		out = append(out, p)
	}
	return out
}

// value fills in a word that the shell does not split, such as the value of an assignment.
func (a *analyzer) value(w *syntax.Word) expansion { return a.fill(w, expansion{whole: true}) }

func (a *analyzer) fill(w *syntax.Word, e expansion) expansion {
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
			a.variable(e, "HOME", false)
			v = v[1:]
		}
		e.text += unescape(v, quoted)
	case *syntax.SglQuoted:
		v := p.Value
		if p.Dollar { // $'a\tb'
			var err error
			if v, err = expand.Literal(nil, &syntax.Word{Parts: []syntax.WordPart{p}}); err != nil {
				v = unknownPart
			}
		}
		e.text += v
	case *syntax.DblQuoted:
		for _, q := range p.Parts {
			a.part(e, q, true, false)
		}
	case *syntax.ParamExp:
		a.param(e, p, !quoted && !e.whole)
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

// plainParam tells if p is $name or ${name}.
func plainParam(p *syntax.ParamExp) bool {
	return p.Param != nil && !p.Excl && !p.Length && !p.Width && !p.IsSet && p.Index == nil && p.Slice == nil && p.Repl == nil && p.Exp == nil && p.Names == 0
}

func (a *analyzer) param(e *expansion, p *syntax.ParamExp, split bool) {
	if !plainParam(p) {
		a.scan(p)
		if p.Param != nil {
			e.unknown = append(e.unknown, "$"+p.Param.Value)
		}
		e.text += unknownPart
		return
	}
	a.variable(e, p.Param.Value, split)
}

// variable adds the value of a variable to a word. split: the value is not in quotes, so bash splits it at
// space, tab and line end, and reads it as a glob. zsh does not.
func (a *analyzer) variable(e *expansion, name string, split bool) {
	v, ok := a.lookup(name)
	_, ifs := a.vars["IFS"] // with a new IFS, bash can split each value
	switch {
	case !ok:
		v = unknownPart
	case split && (ifs || strings.ContainsAny(v, " \t\n*?[")):
		// The shells run different words. A secret path in one of them stays one.
		if slices.ContainsFunc(append(strings.Fields(v), v), SecretPath) {
			a.group(session.GroupSecrets)
		}
		v, ok = splitPart, false
	}
	if !ok {
		e.unknown = append(e.unknown, "$"+name)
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

// numberText matches an empty text and a number of a shell: also 10#09, and the floats of zsh.
var numberText = regexp.MustCompile(`^\s*([+-]?(0[xX][0-9a-fA-F]+|[0-9]+#\w*|[0-9]+(\.[0-9]*)?([eE][+-]?[0-9]+)?))?\s*$`)

// operand checks an operand of -eq and the other number tests of [[ ]]. bash runs it as arithmetic, which can
// set a variable, also through the name of a variable. So the text must be a number or a plain name.
func (a *analyzer) operand(x syntax.TestExpr) {
	w, ok := x.(*syntax.Word)
	if !ok {
		a.unsure("arithmetic")
		return
	}
	a.number(w)
}

// number checks a word that arithmetic reads. A text that is not a number or a name can set a variable.
func (a *analyzer) number(w *syntax.Word) {
	text := a.lineText(w.Parts)
	for range maxLoops { // a name can give a name
		if numberText.MatchString(text) {
			return
		}
		if !syntax.ValidName(text) {
			break
		}
		// A value from outside of the line is data.
		if text = strings.ReplaceAll(a.vars[text], unknownPart, ""); text == "" {
			return
		}
	}
	a.unsure("arithmetic")
}

// arithmNode checks the arithmetic of a node.
func (a *analyzer) arithmNode(n syntax.Node) {
	switch p := n.(type) {
	case *syntax.ArithmExp:
		a.arithm(p.X)
	case *syntax.ArithmCmd:
		a.arithm(p.X)
	case *syntax.LetClause:
		a.arithm(p.Exprs...)
	case *syntax.CStyleLoop:
		a.arithm(p.Init, p.Cond, p.Post)
	case *syntax.ParamExp:
		if p.Excl && p.Index == nil && p.Names == 0 {
			a.subscript(a.vars[p.Param.Value]) // ${!x} reads the name in x
		}
		a.arithm(p.Index)
		if p.Slice != nil {
			a.arithm(p.Slice.Offset, p.Slice.Length)
		}
	case *syntax.Assign:
		a.arithm(p.Index)
	case *syntax.ArrayElem:
		a.arithm(p.Index)
	}
}

// arithm checks each value that arithmetic reads: bash and zsh run the text of a value as more arithmetic.
func (a *analyzer) arithm(xs ...syntax.ArithmExpr) {
	for _, x := range xs {
		switch p := x.(type) {
		case *syntax.BinaryArithm:
			a.arithm(p.X, p.Y)
		case *syntax.UnaryArithm:
			a.arithm(p.X)
		case *syntax.ParenArithm:
			a.arithm(p.X)
		case *syntax.Word:
			if l := p.Lit(); l != "@" && l != "*" { // ${a[@]}
				a.number(p)
			}
		}
	}
}

// arrayName matches a name, also with a subscript that runs nothing.
var arrayName = regexp.MustCompile(`^[A-Za-z_]\w*(\[(@|\*|[0-9]+|[A-Za-z_]\w*)?\])?$`)

// subscript checks a name that a test or a builtin reads: bash and zsh run the text in its [ ].
func (a *analyzer) subscript(name string) {
	base, _, ok := strings.Cut(name, "[")
	if ok && syntax.ValidName(base) && !arrayName.MatchString(name) {
		a.unsure("arithmetic")
	}
}

// lineText gives the text of a word that the line writes. A part that the check cannot read gives no text.
func (a *analyzer) lineText(parts []syntax.WordPart) string {
	var b strings.Builder
	for _, p := range parts {
		switch p := p.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			b.WriteString(a.lineText(p.Parts))
		case *syntax.ParamExp:
			if plainParam(p) {
				v, _ := a.lookup(p.Param.Value)
				b.WriteString(strings.ReplaceAll(v, unknownPart, ""))
			}
		}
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
	names := written(prog, args)
	// A word that bash splits can be the flag and the name of printf or wait.
	if (prog == "printf" || prog == "print" || prog == "wait") && len(args) > 0 && isSplit(args[0]) {
		names = args[:1]
	}
	for _, name := range names {
		name, _, _ = strings.Cut(name, "?") // zsh: read "name?prompt"
		a.subscript(name)
		name, _, _ = strings.Cut(name, "[")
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
	case "wait": // wait -p name, also as -pname
		var names []string
		for i, x := range args {
			if flag, name, ok := strings.Cut(x, "p"); ok && strings.HasPrefix(flag, "-") {
				names = append(names, cmp.Or(name, wordAt(args)(i+1)))
			}
		}
		return names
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
