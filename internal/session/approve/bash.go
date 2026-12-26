package approve

import (
	"cmp"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/shellcmd"
	"github.com/oversire/cli/internal/session"
	"mvdan.cc/sh/v3/syntax"
)

const (
	maxScript = 256 << 10
	maxDepth  = 3
	maxLoops  = 6 // loops in loops
	// unknownPart marks the part of a word that the check cannot read.
	unknownPart = "\x00"
	// splitPart marks a known value that bash makes into other words. zsh keeps it as one word.
	splitPart = unknownPart + "\x01"
)

// Env is what the check knows about the session.
type Env struct {
	Cwd, Root, Home, TmpDir string
	ReadFile                func(string) ([]byte, error)
}

// Command is one simple command, with its words filled in.
type Command struct {
	Argv []string
	Dir  string // the folder where it runs; "" when unknown
	// Unknown lists the variables with no known value ("$NAME") and other unknown input ("xargs input").
	Unknown   []string
	Redirects []string // the files that its redirects name
	From      string   // "", "$()", "bash -c", "trap" or "npm run <name>"
}

// Analysis is what the check found in a shell line.
type Analysis struct {
	Commands  []Command
	Groups    []session.AskGroup
	Unsure    string // not empty: the line cannot be read for sure
	TestsOnly bool
}

// Analyze reads a shell line. It runs nothing.
func Analyze(command string, env Env) Analysis {
	a := &analyzer{env: env, out: &Analysis{}, vars: map[string]string{}, exported: map[string]bool{}, dir: env.Cwd}
	a.script(command)
	out := a.out
	if out.Unsure != "" {
		return *out
	}
	// The commands that a test line may add to a test or build command.
	testHelpers := []string{"cd", "echo", "true", "pwd", "tail", "head", "grep", "wc"}
	out.TestsOnly = len(out.Commands) > 0
	for _, c := range out.Commands {
		if len(c.Argv) > 0 && !shellcmd.IsTestOrBuild(c.Argv) && !slices.Contains(testHelpers, path.Base(c.Argv[0])) {
			out.TestsOnly = false
		}
	}
	return *out
}

type analyzer struct {
	env      Env
	out      *Analysis
	vars     map[string]string // the variables that the line sets; unknownPart in a value: the check cannot read it
	exported map[string]bool   // false: the line removed it from the environment
	dir      string
	from     string
	depth    int
	loops    int
	piped    bool // in a part of a pipeline that reads the part before it
}

func (a *analyzer) unsure(why string) {
	if a.out.Unsure == "" {
		a.out.Unsure = why
	}
}

func (a *analyzer) script(src string) {
	if len(src) > maxScript {
		a.unsure("too long")
		return
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "")
	if err != nil {
		a.unsure("parse")
		return
	}
	a.stmts(f.Stmts)
}

// nested reads a script that runs in a new shell.
func (a *analyzer) nested(src, dir string, vars map[string]string, from string) {
	if a.depth+1 > maxDepth {
		a.unsure("too deep")
		return
	}
	child := &analyzer{env: a.env, out: a.out, vars: vars, exported: map[string]bool{}, dir: dir, from: from, depth: a.depth + 1}
	for k := range vars {
		child.exported[k] = true
	}
	child.script(src)
}

// sub runs f in a subshell: its changes of variables and folder end with it.
func (a *analyzer) sub(f func()) {
	vars, exported, dir, from := maps.Clone(a.vars), maps.Clone(a.exported), a.dir, a.from
	f()
	a.vars, a.exported, a.dir, a.from = vars, exported, dir, from
}

// maybe runs f for code that may not run: what f changes is unknown after it.
func (a *analyzer) maybe(f func()) {
	vars, exported, dir := maps.Clone(a.vars), maps.Clone(a.exported), a.dir
	f()
	for name, v := range a.vars {
		if old, ok := vars[name]; !ok || old != v {
			a.vars[name] = unknownPart
		}
	}
	// An export in f may not occur.
	maps.DeleteFunc(a.exported, func(name string, on bool) bool { return on && !exported[name] })
	if a.dir != dir {
		a.dir = ""
	}
}

// loop reads a loop until a pass changes nothing, so it also sees the values of the later passes.
func (a *analyzer) loop(cond, do []*syntax.Stmt) {
	if a.loops == maxLoops {
		a.unsure("too deep")
		return
	}
	a.loops++
	defer func() { a.loops-- }()
	a.stmts(cond)
	for a.out.Unsure == "" {
		vars, dir := maps.Clone(a.vars), a.dir
		a.maybe(func() {
			a.stmts(do)
			a.stmts(cond)
		})
		if a.dir == dir && maps.Equal(vars, a.vars) {
			return
		}
	}
}

func (a *analyzer) stmts(list []*syntax.Stmt) {
	for _, s := range list {
		if a.out.Unsure != "" {
			return
		}
		a.stmt(s)
	}
}

func (a *analyzer) stmt(s *syntax.Stmt) {
	if s.Background {
		a.sub(func() { a.foreground(s) })
		return
	}
	a.foreground(s)
}

func (a *analyzer) foreground(s *syntax.Stmt) {
	if call, ok := s.Cmd.(*syntax.CallExpr); ok {
		a.call(call, s.Redirs)
		return
	}
	a.compoundRedirects(s.Redirs)
	switch c := s.Cmd.(type) {
	case nil:
	case *syntax.BinaryCmd:
		a.binary(c)
	case *syntax.Block:
		a.stmts(c.Stmts)
	case *syntax.Subshell:
		a.sub(func() { a.stmts(c.Stmts) })
	case *syntax.IfClause:
		a.ifClause(c)
	case *syntax.WhileClause:
		a.loop(c.Cond, c.Do)
	case *syntax.ForClause:
		a.forClause(c)
	case *syntax.CaseClause:
		a.caseClause(c)
	case *syntax.TimeClause:
		if c.Stmt != nil {
			a.stmt(c.Stmt)
		}
	case *syntax.DeclClause:
		a.declStmt(c, s.Redirs)
	case *syntax.TestClause, *syntax.ArithmCmd:
		a.scan(c)
	case *syntax.LetClause:
		a.let(c)
	default:
		// FuncDecl, coproc and the other forms.
		a.unsure("syntax")
	}
}

// compoundRedirects records the redirects of a statement that is not a simple command.
func (a *analyzer) compoundRedirects(rs []*syntax.Redirect) {
	if len(rs) == 0 {
		return
	}
	c := Command{}
	a.redirects(rs, &c)
	if len(c.Redirects) > 0 || len(c.Unknown) > 0 {
		a.record(c)
	}
}

// binary walks a chain of &&, || or a pipeline. The first part always runs; the parts after && and || may not.
func (a *analyzer) binary(b *syntax.BinaryCmd) {
	if b.Op == syntax.Pipe || b.Op == syntax.PipeAll {
		a.sub(func() { a.stmt(b.X) })
		defer func(piped bool) { a.piped = piped }(a.piped)
		a.piped = true
		a.maybe(func() { a.stmt(b.Y) }) // zsh runs the last part in the shell itself
		return
	}
	var chain []*syntax.Stmt
	var ops []syntax.BinCmdOperator
	for {
		chain, ops = append(chain, b.Y), append(ops, b.Op)
		next, ok := b.X.Cmd.(*syntax.BinaryCmd)
		if !ok || next.Op == syntax.Pipe || next.Op == syntax.PipeAll || len(b.X.Redirs) > 0 {
			chain = append(chain, b.X)
			break
		}
		b = next
	}
	slices.Reverse(chain)
	slices.Reverse(ops)
	a.stmt(chain[0])
	// The && parts before the first || run as one group. From that || on, a part can run when the part
	// before it did not, so each part runs alone.
	n := slices.Index(ops, syntax.OrStmt)
	if n < 0 {
		n = len(ops)
	}
	a.maybe(func() { a.stmts(chain[1 : 1+n]) })
	for _, s := range chain[1+n:] {
		a.maybe(func() { a.stmts([]*syntax.Stmt{s}) })
	}
}

func (a *analyzer) ifClause(c *syntax.IfClause) {
	a.stmts(c.Cond)
	a.maybe(func() { a.stmts(c.Then) })
	if c.Else != nil {
		a.maybe(func() { a.ifClause(c.Else) })
	}
}

func (a *analyzer) forClause(c *syntax.ForClause) {
	switch l := c.Loop.(type) {
	case *syntax.WordIter:
		for _, w := range l.Items {
			a.scan(w)
		}
		a.vars[l.Name.Value] = unknownPart
	case *syntax.CStyleLoop:
		a.scan(l)
	}
	if c.Select {
		a.vars["REPLY"] = unknownPart
	}
	a.loop(nil, c.Do)
}

func (a *analyzer) caseClause(c *syntax.CaseClause) {
	a.scan(c.Word)
	for _, it := range c.Items {
		for _, p := range it.Patterns {
			a.scan(p)
		}
		a.maybe(func() { a.stmts(it.Stmts) })
	}
}

// scan finds the commands and the assignments in a node that the check does not follow (tests, arithmetic,
// patterns).
func (a *analyzer) scan(n syntax.Node) {
	if n == nil {
		return
	}
	syntax.Walk(n, func(x syntax.Node) bool {
		switch p := x.(type) {
		case *syntax.CmdSubst:
			a.cmdSubst(p)
			return false
		case *syntax.ProcSubst:
			a.unsure("process substitution")
			return false
		case *syntax.BinaryTest:
			switch p.Op {
			case syntax.TsEql, syntax.TsNeq, syntax.TsLss, syntax.TsLeq, syntax.TsGtr, syntax.TsGeq:
				a.operand(p.X)
				a.operand(p.Y)
			}
		}
		a.sideEffect(x)
		return true
	})
}

func (a *analyzer) cmdSubst(p *syntax.CmdSubst) {
	a.sub(func() {
		a.from = "$()"
		a.stmts(p.Stmts)
	})
}

func (a *analyzer) declStmt(c *syntax.DeclClause, redirs []*syntax.Redirect) {
	if len(redirs) > 0 {
		a.maybe(func() { a.decl(c) }) // the redirect can fail, and then the old values stay
		return
	}
	a.decl(c)
}

// decl handles export, declare and typeset. The other forms (local, readonly, nameref) can stop a later value,
// so the check is not sure about them.
func (a *analyzer) decl(c *syntax.DeclClause) {
	variant := c.Variant.Value
	if variant != "export" && variant != "declare" && variant != "typeset" {
		a.unsure(variant)
		return
	}
	// A prefix stays in some shells only.
	a.maybe(func() {
		for _, as := range c.Assigns {
			a.assign(as)
		}
	})
	removes := false
	for _, as := range c.Args {
		name := ""
		if as.Name != nil {
			a.assign(as)
			name = as.Name.Value
		} else {
			// A flag, or a word such as "NAME=value" or $x.
			word := a.expand(as.Value).text
			if strings.HasPrefix(word, "-") || strings.HasPrefix(word, "+") {
				removes = a.declFlag(variant, word) || removes
				continue
			}
			n, value, set := strings.Cut(word, "=")
			if !syntax.ValidName(n) {
				a.unsure(variant)
				return
			}
			if set {
				a.vars[n] = value
			}
			name = n
		}
		switch {
		case removes:
			a.drop(name)
		case variant == "export":
			a.exported[name] = true
		}
	}
}

// declFlag reads a flag of decl. It tells if the flag removes the names from the environment.
func (a *analyzer) declFlag(variant, flag string) (removes bool) {
	if flag == "--" {
		return false
	}
	if flag[0] == '+' {
		return strings.Contains(flag, "x")
	}
	// The other flags change the value (-i, -l, -u) or make a name of a name (-n).
	allowed := "xgaApf"
	if variant == "export" {
		allowed = "nfp"
	}
	if strings.Trim(flag[1:], allowed) != "" {
		a.unsure(variant + " " + flag)
	}
	return variant == "export" && strings.Contains(flag, "n")
}

// assign sets a variable. A value that the check cannot read makes the variable unknown.
func (a *analyzer) assign(as *syntax.Assign) {
	if as.Naked {
		return // export X keeps the value
	}
	value := ""
	switch {
	case as.Array != nil || as.Index != nil || as.Append:
		a.scan(as)
		value = unknownPart
	case as.Value != nil:
		value = a.value(as.Value).text
	}
	a.vars[as.Name.Value] = value
}

func (a *analyzer) call(c *syntax.CallExpr, redirs []*syntax.Redirect) {
	cmd := Command{}
	input := a.redirects(redirs, &cmd)
	if input != nil && a.piped {
		input = append(input, unknownPart) // zsh gives the pipe and the redirect to the command
	}
	for _, w := range c.Args {
		e := a.expand(w)
		if e.text == "" && !quoted(w) {
			continue // the shell removes this word
		}
		if len(cmd.Argv) == 0 && (e.text == "" || strings.Contains(e.text, unknownPart)) {
			a.unsure("program")
			return
		}
		cmd.Argv = append(cmd.Argv, e.text)
		cmd.Unknown = append(cmd.Unknown, e.unknown...)
	}
	if len(cmd.Argv) == 0 {
		// With no program, the assignments stay in the shell.
		a.keep(c.Assigns, len(redirs) > 0)
		if len(cmd.Redirects) > 0 || len(cmd.Unknown) > 0 {
			a.record(cmd)
		}
		return
	}
	// A prefix is only for the command. A later part of it sees an earlier part.
	prefix := map[string]string{}
	a.sub(func() {
		for _, as := range c.Assigns {
			a.assign(as)
			prefix[as.Name.Value] = a.vars[as.Name.Value]
		}
	})
	a.run(cmd, prefix, input)
	// A POSIX shell keeps the prefix of a special builtin.
	switch cmd.Argv[0] {
	case ":", ".", "break", "continue", "exec", "exit", "return", "set", "shift", "times", "trap", "unset":
		for name := range prefix {
			a.vars[name] = unknownPart
		}
	}
}

// keep sets the variables of assignments with no program. With a redirect that fails, zsh keeps the old value.
func (a *analyzer) keep(assigns []*syntax.Assign, redirected bool) {
	for _, as := range assigns {
		a.assign(as)
		if redirected {
			a.vars[as.Name.Value] = unknownPart
		}
	}
}

func quoted(w *syntax.Word) bool {
	return slices.ContainsFunc(w.Parts, func(p syntax.WordPart) bool {
		switch p.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		}
		return false
	})
}

// redirects reads the targets of redirects and the commands in here-documents. input holds the texts
// that they put on the standard input, with unknownPart for a text that the check cannot read.
func (a *analyzer) redirects(rs []*syntax.Redirect, c *Command) (input []string) {
	for _, r := range rs {
		if r.N != nil && strings.HasPrefix(r.N.Value, "{") {
			a.vars[strings.Trim(r.N.Value, "{}")] = unknownPart // {name}>file sets name
		}
		text := unknownPart
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			text = a.heredoc(r)
		case syntax.WordHdoc:
			text = a.hereString(r.Word)
		default:
			if r.Word != nil {
				e := a.expand(r.Word)
				c.Redirects = append(c.Redirects, e.text)
				c.Unknown = append(c.Unknown, e.unknown...)
			}
			if r.Op != syntax.RdrIn && r.Op != syntax.RdrInOut && r.Op != syntax.DplIn {
				continue
			}
		}
		if r.N == nil || r.N.Value == "0" {
			input = append(input, text)
		}
	}
	return input
}

// heredoc reads a here-document. It gives the text that the command gets, or unknownPart.
func (a *analyzer) heredoc(r *syntax.Redirect) string {
	if r.Hdoc != nil {
		a.value(r.Hdoc)
	}
	// Only the text of a quoted delimiter is sure to be that text.
	switch {
	case !quoted(r.Word) && !strings.Contains(r.Word.Lit(), `\`):
		return unknownPart
	case r.Hdoc == nil:
		return ""
	}
	return r.Hdoc.Lit()
}

func (a *analyzer) hereString(w *syntax.Word) string {
	syntax.Walk(w, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			a.unsure("here-string")
		}
		return true
	})
	return a.value(w).text
}

// run follows wrappers (env, timeout, bash -c, npm run) down to the commands that really run.
func (a *analyzer) run(c Command, prefix map[string]string, input []string) {
	for len(c.Argv) > 0 {
		prog := path.Base(c.Argv[0])
		if a.builtin(prog, c, prefix) {
			return
		}
		switch prog {
		case "bash", "sh", "zsh", "dash", "ksh":
			if a.shell(c, prefix, input) {
				return
			}
		case "npm", "pnpm", "yarn", "bun":
			a.record(c)
			a.npm(c, prefix)
			return
		case "env", "sudo", "doas":
			if prog != "env" {
				a.record(c)
			}
			if a.reenv(prog, c.Argv[1:], prefix) {
				// env -C runs the command in a folder that the check does not follow.
				defer func(dir string) { a.dir = dir }(a.dir)
				a.dir = ""
			}
		case "xargs":
			input = nil // xargs reads the input itself
		}
		inner, more, isWrapper := unwrap(prog, c.Argv[1:])
		if !isWrapper {
			a.record(c)
			return
		}
		if hidden(c.Argv[1:len(c.Argv)-len(inner)], inner) {
			a.unsure("program")
			return
		}
		if inner == nil {
			return
		}
		if more {
			c.Unknown = append(c.Unknown, "xargs input")
		}
		c.Argv = inner
	}
}

// hidden tells if the check cannot read the program of a wrapper, or bash can make it from the words
// of the wrapper.
func hidden(own, inner []string) bool {
	if len(inner) > 0 && (isSplit(inner[0]) || strings.Contains(path.Base(inner[0]), unknownPart)) {
		return true
	}
	return slices.ContainsFunc(own, isSplit)
}

func isSplit(word string) bool { return strings.Contains(word, splitPart) }

// builtin handles a command that can change the shell. It tells if prog is one.
func (a *analyzer) builtin(prog string, c Command, prefix map[string]string) bool {
	args := c.Argv[1:]
	switch prog {
	case "eval", "source", ".", "alias", "export", "declare", "typeset", "local", "readonly", "let", "integer", "float":
		// The check does not read the words of the builtins that run text, declare or calculate here.
		a.unsure(prog)
		return true
	case "cd":
	case "pushd":
		// With no folder or with a flag, pushd does not go to its argument.
		if len(args) != 1 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "+") {
			args = []string{unknownPart}
		}
	case "popd":
		args = []string{unknownPart}
	case "trap":
		a.record(c)
		a.trap(args)
		return true
	case "unset", "read", "mapfile", "readarray", "getopts", "printf", "print", "wait":
		a.record(c)
		a.writes(prog, args)
		return true
	default:
		return false
	}
	a.record(c)
	a.chdir(args, prefix)
	return true
}

// reenv adds to prefix what env, sudo or doas changes for its command. It tells if the folder changes.
func (a *analyzer) reenv(prog string, args []string, prefix map[string]string) (moves bool) {
	inner, _, _ := unwrap(prog, args)
	own := args[:len(args)-len(inner)]
	// sudo, doas and a flag of env can remove each variable.
	if prog != "env" || slices.ContainsFunc(own, func(x string) bool { return strings.HasPrefix(x, "-") }) {
		for name := range a.vars {
			prefix[name] = unknownPart
		}
		prefix["HOME"], prefix["TMPDIR"] = unknownPart, unknownPart
	}
	for _, x := range own {
		if name, value, ok := strings.Cut(x, "="); ok && !strings.HasPrefix(x, "-") {
			prefix[name] = value
		}
		if prog != "env" || !strings.HasPrefix(x, "-") {
			continue
		}
		switch flag, _ := argFlag(x, envArgFlags); {
		case flag == "-C" || strings.HasPrefix(x, "--chdir"):
			moves = true
		case flag == "-S" || strings.HasPrefix(x, "--split-string"):
			a.unsure("env -S") // env makes its command from a text
		}
	}
	return moves
}

// shell reads the script that a shell gets as text. It tells false when the shell runs a script file or
// only prints.
func (a *analyzer) shell(c Command, prefix map[string]string, input []string) (read bool) {
	script, from := shellCall(c.Argv[1:])
	switch {
	case from == shellFile:
		if isSplit(script) {
			a.unsure("shell script")
		}
		return false
	case from == shellInput && input == nil:
		a.unsure("shell input")
		return true
	case from == shellInput:
		script = strings.Join(input, "\n")
	}
	// The arguments of the script and the redirects can name a secret file.
	if slices.ContainsFunc(c.Argv[1:], SecretPath) || slices.ContainsFunc(c.Redirects, SecretPath) {
		a.group(session.GroupSecrets)
	}
	if strings.Contains(script, unknownPart) {
		a.unsure("shell script")
		return true
	}
	a.nested(script, a.dir, a.childVars(prefix), "bash -c")
	return true
}

// trap reads the script of a trap. It runs at a time that the check does not know, so the folder and
// the variables that it gets are unknown.
func (a *analyzer) trap(args []string) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	switch {
	case len(args) > 0 && strings.Contains(args[0], unknownPart):
		a.unsure("trap")
	// With one word, trap resets a signal. "-" and "" set no script, and a flag only prints.
	case len(args) > 1 && args[0] != "" && !strings.HasPrefix(args[0], "-"):
		a.nested(args[0], "", map[string]string{"HOME": unknownPart, "TMPDIR": unknownPart}, "trap")
	}
}

// record adds a command and its groups.
func (a *analyzer) record(c Command) {
	c.Dir, c.From = a.dir, a.from
	a.out.Commands = append(a.out.Commands, c)
	gs := groupsOf(c, a.env)
	for _, g := range gs {
		a.group(g)
	}
	if len(c.Unknown) == 0 {
		return
	}
	prog := ""
	if len(c.Argv) > 0 {
		prog = path.Base(c.Argv[0])
	}
	// The first two words after most programs select the group.
	split := wordGroups(prog) && slices.ContainsFunc(c.Argv[1:min(3, len(c.Argv))], isSplit)
	if len(gs) > 0 || prog == "rm" || prog == "git" || split {
		u := c.Unknown[0]
		if strings.HasPrefix(u, "$") {
			a.unsure("variable " + u)
		} else {
			a.unsure("unknown " + u)
		}
	}
}

func (a *analyzer) group(g session.AskGroup) {
	if !slices.Contains(a.out.Groups, g) {
		a.out.Groups = append(a.out.Groups, g)
	}
}

// chdir follows cd. An unknown target makes the folder unknown.
func (a *analyzer) chdir(args []string, prefix map[string]string) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		args = args[1:]
	}
	if len(args) == 0 {
		home, ok := prefix["HOME"]
		if !ok {
			home, _ = a.lookup("HOME")
		}
		args = []string{cmp.Or(home, unknownPart)}
	}
	cdpath := a.vars["CDPATH"] + prefix["CDPATH"]
	switch to := args[0]; {
	case to == "-" || strings.HasPrefix(to, "~") || strings.Contains(to, unknownPart):
		a.dir = ""
	case path.IsAbs(to):
		a.dir = path.Clean(to)
	case a.dir == "" || cdpath != "":
		a.dir = ""
	default:
		a.dir = path.Join(a.dir, to)
	}
	a.vars["PWD"], a.vars["OLDPWD"] = cmp.Or(a.dir, unknownPart), unknownPart
}

type shellSource int

const (
	shellFile  shellSource = iota // a script file, or no script
	shellText                     // the word after -c
	shellInput                    // the standard input
)

// shellCall tells where a shell gets its script. script is the text of -c or the name of the script file.
func shellCall(args []string) (script string, from shellSource) {
	on, off, args := shellFlags(args)
	switch text := strings.Contains(on+off, "c"); {
	case !text && strings.Contains(on, "n"):
		return "", shellFile // the shell runs nothing
	case text && len(args) == 0:
		return unknownPart, shellText
	case text:
		return args[0], shellText
	case strings.Contains(on+off, "s") || len(args) == 0 || args[0] == "/dev/stdin" || args[0] == "/dev/fd/0":
		return "", shellInput
	}
	return args[0], shellFile
}

// shellFlags reads the flags of a shell. on holds the letters of the -x words and off those of the +x words.
// --version and --help count as -n.
func shellFlags(args []string) (on, off string, rest []string) {
	for len(args) > 0 {
		x := args[0]
		switch {
		case x == "-" || x == "--":
			return on, off, args[1:]
		case strings.HasPrefix(x, "--"):
			args = args[1:]
			switch x {
			case "--version", "--help":
				on += "n"
			case "--rcfile", "--init-file":
				args = args[min(1, len(args)):]
			}
		case len(x) > 1 && (x[0] == '-' || x[0] == '+'):
			name := strings.IndexAny(x, "oO") // the flag that takes the name of an option
			if name >= 0 && name < len(x)-1 {
				return "c", "", nil // in -oNAME, zsh reads a name and bash reads more flags
			}
			if x[0] == '-' {
				on += x[1:]
			} else {
				off += x[1:]
			}
			args = args[1:]
			if name >= 0 {
				args = args[min(1, len(args)):]
			}
		default:
			return on, off, args
		}
	}
	return on, off, nil
}

// envArgFlags are the flags of env that take an argument.
var envArgFlags = []string{"-u", "-C", "-P", "-S"} //nolint:gochecknoglobals // a constant list

// unwrap gives the command that a wrapper runs. more is true when the wrapper adds input (xargs).
// inner is nil when the wrapper runs no command. ok is false when prog is no wrapper.
func unwrap(prog string, args []string) (inner []string, more, ok bool) {
	switch prog {
	case "nohup", "builtin": // the command starts at the first argument
	case "env":
		args = dropWhile(skipFlags(args, envArgFlags...), func(x string) bool { return strings.Contains(x, "=") && !strings.HasPrefix(x, "-") })
	case "timeout":
		args = skipFlags(args, "-s", "-k")
		args = args[min(1, len(args)):] // the duration
	case "xargs":
		args, more = skipFlags(args, "-I", "-J", "-L", "-n", "-P", "-s", "-d", "-E", "-a", "-R", "-S"), true
	case "nice":
		args = skipFlags(args, "-n")
	case "time":
		args = skipFlags(args, "-f", "-o")
	case "exec":
		args = skipFlags(args, "-a")
	case "command":
		if slices.Contains(args, "-v") || slices.Contains(args, "-V") {
			return nil, false, true
		}
		args = skipFlags(args)
	case "sudo":
		args = dropWhile(skipFlags(args, "-u", "-g", "-h", "-p", "-C", "-U", "-r", "-t", "-D", "-R", "-T"),
			func(x string) bool { return strings.Contains(x, "=") })
	case "doas":
		args = skipFlags(args, "-u", "-C")
	default:
		return nil, false, false
	}
	if len(args) == 0 {
		return nil, more, true
	}
	return args, more, true
}

// skipFlags gives the arguments after the flags of a wrapper. withArg lists the flags that take an argument.
func skipFlags(args []string, withArg ...string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		f := args[0]
		args = args[1:]
		if f == "--" {
			break
		}
		if flag, value := argFlag(f, withArg); flag != "" && value == "" && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

// argFlag finds the flag of withArg in one word, also in a group such as -iu. value is the rest of the word.
func argFlag(word string, withArg []string) (flag, value string) {
	if slices.Contains(withArg, word) {
		return word, ""
	}
	if strings.HasPrefix(word, "--") {
		return "", ""
	}
	for i := 1; i < len(word); i++ {
		if f := "-" + word[i:i+1]; slices.Contains(withArg, f) {
			return f, word[i+1:]
		}
	}
	return "", ""
}

func dropWhile(args []string, drop func(string) bool) []string {
	for len(args) > 0 && drop(args[0]) {
		args = args[1:]
	}
	return args
}
