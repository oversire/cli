package approve

import (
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
	vars     map[string]string // the known variables
	exported map[string]bool
	dir      string
	from     string
	depth    int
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
	vars, dir, from := maps.Clone(a.vars), a.dir, a.from
	f()
	a.vars, a.dir, a.from = vars, dir, from
}

// maybe runs f for code that may not run: what f changes is unknown after it.
func (a *analyzer) maybe(f func()) {
	old, dir := maps.Clone(a.vars), a.dir
	f()
	kept := map[string]string{}
	for k, v := range old {
		if now, ok := a.vars[k]; ok && now == v {
			kept[k] = v
		}
	}
	a.vars = kept
	if a.dir != dir {
		a.dir = ""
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
		a.stmts(c.Cond)
		a.maybe(func() { a.stmts(c.Do) })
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
	case *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause:
		a.scan(c)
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
		a.sub(func() { a.stmt(b.Y) })
		return
	}
	var chain []*syntax.Stmt
	for {
		chain = append(chain, b.Y)
		next, ok := b.X.Cmd.(*syntax.BinaryCmd)
		if !ok || next.Op == syntax.Pipe || next.Op == syntax.PipeAll || len(b.X.Redirs) > 0 {
			chain = append(chain, b.X)
			break
		}
		b = next
	}
	slices.Reverse(chain)
	a.stmt(chain[0])
	a.maybe(func() {
		for _, s := range chain[1:] {
			if a.out.Unsure == "" {
				a.stmt(s)
			}
		}
	})
}

func (a *analyzer) ifClause(c *syntax.IfClause) {
	a.stmts(c.Cond)
	a.maybe(func() { a.stmts(c.Then) })
	if c.Else != nil {
		a.maybe(func() { a.ifClause(c.Else) })
	}
}

func (a *analyzer) forClause(c *syntax.ForClause) {
	var name string
	switch l := c.Loop.(type) {
	case *syntax.WordIter:
		name = l.Name.Value
		for _, w := range l.Items {
			a.scan(w)
		}
	case *syntax.CStyleLoop:
		a.scan(l)
	}
	a.maybe(func() {
		delete(a.vars, name)
		a.stmts(c.Do)
	})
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

// scan finds the commands in a node that the check does not follow (tests, arithmetic, patterns).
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
		return true
	})
}

func (a *analyzer) cmdSubst(p *syntax.CmdSubst) {
	a.sub(func() {
		a.from = "$()"
		a.stmts(p.Stmts)
	})
}

// decl handles export, local, declare and readonly.
func (a *analyzer) decl(c *syntax.DeclClause) {
	export := c.Variant != nil && c.Variant.Value == "export"
	for _, as := range append(slices.Clone(c.Assigns), c.Args...) {
		a.assign(as, export)
	}
}

// assign sets a variable. A value that the check cannot read makes the variable unknown.
func (a *analyzer) assign(as *syntax.Assign, export bool) {
	if as.Array != nil || as.Index != nil {
		a.scan(as.Array)
		if as.Name != nil {
			delete(a.vars, as.Name.Value)
		}
		return
	}
	if as.Name == nil {
		a.scan(as.Value)
		return
	}
	name := as.Name.Value
	if export {
		a.exported[name] = true
	}
	if as.Value == nil {
		return
	}
	e := a.expand(as.Value)
	if as.Append || len(e.unknown) > 0 || strings.Contains(e.text, unknownPart) {
		delete(a.vars, name)
		return
	}
	a.vars[name] = e.text
}

func (a *analyzer) call(c *syntax.CallExpr, redirs []*syntax.Redirect) {
	cmd := Command{}
	a.redirects(redirs, &cmd)
	prefix := map[string]string{}
	for _, as := range c.Assigns {
		if as.Name == nil || as.Value == nil {
			a.scan(as.Value)
			continue
		}
		e := a.expand(as.Value)
		if len(e.unknown) == 0 && !strings.Contains(e.text, unknownPart) {
			prefix[as.Name.Value] = e.text
		}
		if len(c.Args) == 0 {
			a.assign(as, false)
		}
	}
	if len(c.Args) == 0 {
		if len(cmd.Redirects) > 0 || len(cmd.Unknown) > 0 {
			a.record(cmd)
		}
		return
	}
	for i, w := range c.Args {
		e := a.expand(w)
		if i == 0 && (e.text == "" || strings.Contains(e.text, unknownPart)) {
			a.unsure("program")
			return
		}
		cmd.Argv = append(cmd.Argv, e.text)
		cmd.Unknown = append(cmd.Unknown, e.unknown...)
	}
	a.run(cmd, prefix)
}

// redirects reads the targets of redirects and the commands in here-documents.
func (a *analyzer) redirects(rs []*syntax.Redirect, c *Command) {
	for _, r := range rs {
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
		switch prog {
		case "eval", "source", ".":
			a.unsure(prog)
			return
		case "cd", "pushd":
			a.record(c)
			a.chdir(c.Argv[1:])
			return
		case "popd":
			a.record(c)
			a.dir = ""
			return
		case "unset":
			a.record(c)
			for _, v := range c.Argv[1:] {
				delete(a.vars, v)
			}
			return
		case "bash", "sh", "zsh", "dash", "ksh":
			if script, ok := shellScript(c.Argv[1:]); ok {
				a.shell(script, prefix)
				return
			}
		case "npm", "pnpm", "yarn", "bun":
			a.record(c)
			a.npm(c)
			return
		case "sudo", "doas":
			a.record(c)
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

// shell reads the script of a shell -c call. It gets the exported variables and those of the call.
func (a *analyzer) shell(script string, prefix map[string]string) {
	if strings.Contains(script, unknownPart) {
		a.unsure("shell script")
		return
	}
	vars := map[string]string{}
	for k, v := range a.vars {
		if a.exported[k] {
			vars[k] = v
		}
	}
	maps.Copy(vars, prefix)
	a.nested(script, a.dir, vars, "bash -c")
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
func (a *analyzer) chdir(args []string) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		args = args[1:]
	}
	switch {
	case len(args) == 0:
		a.dir = a.env.Home
	case args[0] == "-" || strings.Contains(args[0], unknownPart):
		a.dir = ""
	case path.IsAbs(args[0]):
		a.dir = path.Clean(args[0])
	case a.dir == "":
	default:
		a.dir = path.Join(a.dir, args[0])
	}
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
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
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
