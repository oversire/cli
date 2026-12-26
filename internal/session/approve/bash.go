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
	From      string   // "", "$()", "bash -c" or "npm run <name>"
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
		a.decl(c)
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
		value = a.expand(as.Value).text
	}
	a.vars[as.Name.Value] = value
}

func (a *analyzer) call(c *syntax.CallExpr, redirs []*syntax.Redirect) {
	cmd := Command{}
	a.redirects(redirs, &cmd)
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
		for _, as := range c.Assigns {
			a.assign(as)
		}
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
	a.run(cmd, prefix)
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

// redirects reads the targets of redirects and the commands in here-documents.
func (a *analyzer) redirects(rs []*syntax.Redirect, c *Command) {
	for _, r := range rs {
		if r.N != nil && strings.HasPrefix(r.N.Value, "{") {
			a.vars[strings.Trim(r.N.Value, "{}")] = unknownPart // {name}>file sets name
		}
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if r.Hdoc != nil {
				a.expand(r.Hdoc)
			}
		case syntax.WordHdoc:
			hasCmd := false
			syntax.Walk(r.Word, func(n syntax.Node) bool {
				switch n.(type) {
				case *syntax.CmdSubst, *syntax.ProcSubst:
					hasCmd = true
				}
				return !hasCmd
			})
			if hasCmd {
				a.unsure("here-string")
			}
			a.scan(r.Word)
		default:
			if r.Word != nil {
				e := a.expand(r.Word)
				c.Redirects = append(c.Redirects, e.text)
				c.Unknown = append(c.Unknown, e.unknown...)
			}
		}
	}
}

// run follows wrappers (env, timeout, bash -c, npm run) down to the commands that really run.
func (a *analyzer) run(c Command, prefix map[string]string) {
	for len(c.Argv) > 0 {
		prog := path.Base(c.Argv[0])
		if a.builtin(prog, c, prefix) {
			return
		}
		switch prog {
		case "bash", "sh", "zsh", "dash", "ksh":
			if script, ok := shellScript(c.Argv[1:]); ok {
				a.shell(script, prefix)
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
		}
		inner, more, isWrapper := unwrap(prog, c.Argv[1:])
		if !isWrapper {
			a.record(c)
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

// builtin handles a command that can change the shell. It tells if prog is one.
func (a *analyzer) builtin(prog string, c Command, prefix map[string]string) bool {
	args := c.Argv[1:]
	switch prog {
	case "eval", "source", ".", "export", "declare", "typeset", "local", "readonly", "let", "integer", "float":
		// The check does not read the words of the builtins that declare or calculate here.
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
		if prog == "env" && (strings.HasPrefix(x, "-C") || strings.HasPrefix(x, "--chdir")) {
			moves = true
		}
	}
	return moves
}

// shell reads the script of a shell -c call.
func (a *analyzer) shell(script string, prefix map[string]string) {
	if strings.Contains(script, unknownPart) {
		a.unsure("shell script")
		return
	}
	a.nested(script, a.dir, a.childVars(prefix), "bash -c")
}

// record adds a command and its groups.
func (a *analyzer) record(c Command) {
	c.Dir, c.From = a.dir, a.from
	a.out.Commands = append(a.out.Commands, c)
	gs := groupsOf(c, a.env)
	for _, g := range gs {
		if !slices.Contains(a.out.Groups, g) {
			a.out.Groups = append(a.out.Groups, g)
		}
	}
	if len(c.Unknown) == 0 {
		return
	}
	prog := ""
	if len(c.Argv) > 0 {
		prog = path.Base(c.Argv[0])
	}
	if len(gs) > 0 || prog == "rm" || prog == "git" {
		u := c.Unknown[0]
		if strings.HasPrefix(u, "$") {
			a.unsure("variable " + u)
		} else {
			a.unsure("unknown " + u)
		}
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

// shellScript gives the script text of `bash -c`. Flags such as -lc count.
func shellScript(args []string) (string, bool) {
	for i, x := range args {
		if !strings.HasPrefix(x, "-") || x == "--" {
			return "", false
		}
		if !strings.HasPrefix(x, "--") && strings.Contains(x, "c") && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// unwrap gives the command that a wrapper runs. more is true when the wrapper adds input (xargs).
// inner is nil when the wrapper runs no command. ok is false when prog is no wrapper.
func unwrap(prog string, args []string) (inner []string, more, ok bool) {
	switch prog {
	case "nohup", "builtin": // the command starts at the first argument
	case "env":
		args = dropWhile(skipFlags(args, "-u", "-C", "-S"), func(x string) bool { return strings.Contains(x, "=") && !strings.HasPrefix(x, "-") })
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
		if slices.Contains(withArg, f) && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

func dropWhile(args []string, drop func(string) bool) []string {
	for len(args) > 0 && drop(args[0]) {
		args = args[1:]
	}
	return args
}
