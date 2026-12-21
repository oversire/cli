package main

import (
	"bufio"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/oversire/cli/appcall"
)

// The CLI parity rule (OVERSIRE-652, "CLI parity" in the root AGENTS.md): each daemon route and each
// app action has an `oversire` command, or a reason. The tables below hold the decisions.
// A family file `<family>_test.go` fills the tables from init(), with the helpers.

var (
	routeCovers      = map[string]string{} // "GET /v1/x" -> command
	internalRoutes   = map[string]string{} // "GET /v1/x" -> reason
	internalCommands = map[string]string{} // "arbor worker" -> reason
	appCovers        = map[string]string{} // action id -> command
)

// builtIDs are the action ids that the CLI builds from parts, so no string literal holds them.
var builtIDs = map[string]string{
	"intake.accept":  `"intake." + sub`,
	"intake.decline": `"intake." + sub`,
	"intake.delete":  `"intake." + sub`,
	"intake.snooze":  `"intake." + sub`,
	"intake.edit":    `"intake." + sub`,
	"item.start":     `"item." + sub`,
	"item.reopen":    `"item." + sub`,
	"vendor.install": `"vendor." + sub`,
	"vendor.remove":  `"vendor." + sub`,

	// The agent and account actions run through the daemon routes. The CLI has no literal of their ids.
	"agent.list": `GET /v1/agents`, "agent.get": `GET /v1/agents/{name}`, "agent.save": `PUT /v1/agents/{name}`, "agent.remove": `DELETE /v1/agents/{name}`,
	"agent.test": `POST /v1/agents/{name}/test`, "account.list": `GET /v1/agent-accounts`, "account.get": `GET /v1/agent-accounts/{id}`,
	"account.save": `PUT /v1/agent-accounts/{id}`, "account.remove": `DELETE /v1/agent-accounts/{id}`, "account.check": `POST /v1/agent-accounts/{id}/check`,
	"account.importScan": `POST /v1/agent-accounts/import (dry run)`, "account.import": `POST /v1/agent-accounts/import`,
}

func put[V any](t map[string]V, table, key string, v V) {
	if _, ok := t[key]; ok {
		panic("parity: " + key + " is twice in " + table)
	}
	t[key] = v
}

// coverRoute says that the command runs the route.
func coverRoute(pattern, cmd string) { put(routeCovers, "routeCovers", pattern, cmd) }

// coverRoutes says that the command runs each route.
func coverRoutes(cmd string, patterns ...string) {
	for _, p := range patterns {
		coverRoute(p, cmd)
	}
}

// internalRoute says that no human or agent runs the route: it is a protocol of the app, the daemons or the hub.
func internalRoute(pattern, reason string) { put(internalRoutes, "internalRoutes", pattern, reason) }

// internalCommand says that no human or agent runs the command: the program runs it as a child process.
func internalCommand(cmd, reason string) { put(internalCommands, "internalCommands", cmd, reason) }

// internalRoutesFor gives the same reason to each route.
func internalRoutesFor(reason string, patterns ...string) {
	for _, p := range patterns {
		internalRoute(p, reason)
	}
}

// coverAction says that the command runs the app action.
func coverAction(id, cmd string) { put(appCovers, "appCovers", id, cmd) }

var routeRE = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /v1/\S*$`)

// moduleRoot is the root of the Go module, from cmd/oversire.
const moduleRoot = "../.."

// goLiterals gives the string literals of the non-test files of the dirs below the module root. It skips contract/.
// Each of dirs is a path relative to the module root. An empty list takes the whole module.
func goLiterals(t *testing.T, dirs ...string) map[string]bool {
	t.Helper()
	lits := map[string]bool{}
	roots := dirs
	if len(roots) == 0 {
		roots = []string{"."}
	}
	for _, d := range roots {
		root := filepath.Join(moduleRoot, d)
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(moduleRoot, p)
			if e.IsDir() {
				if rel == "contract" || (rel != "." && strings.HasPrefix(e.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if b, ok := n.(*ast.BasicLit); ok && b.Kind == token.STRING {
					if s, err := strconv.Unquote(b.Value); err == nil {
						lits[s] = true
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return lits
}

// usageCovers tells if the main usage text names the command. The words of the command must stand
// in the part of a usage line before its description, for example "group approve" in
// "oversire group invite | requests | approve <id> | deny <id>".
func usageCovers(cmd string) bool {
	words := strings.Fields(cmd)
	if len(words) == 0 {
		return false
	}
	for _, line := range strings.Split(usageText(), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "oversire "+words[0])
		if !ok || (rest != "" && rest[0] != ' ') {
			continue
		}
		if i := strings.Index(rest, "  "); i >= 0 {
			rest = rest[:i]
		}
		toks := strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == '|' })
		found := true
		for _, w := range words[1:] {
			if !slices.Contains(toks, w) {
				found = false
			}
		}
		if found {
			return true
		}
	}
	return false
}

func TestRouteParity(t *testing.T) {
	code := map[string]bool{}
	for s := range goLiterals(t) {
		if routeRE.MatchString(s) {
			code[s] = true
		}
	}
	if len(code) < 150 {
		t.Fatalf("only %d routes found. The collector is broken.", len(code))
	}
	for r := range code {
		_, a := routeCovers[r]
		_, b := internalRoutes[r]
		switch {
		case !a && !b:
			t.Errorf("%s has no command and no reason. Add a command and coverRoute, or internalRoute with a reason.", r)
		case a && b:
			t.Errorf("%s is in routeCovers and in internalRoutes", r)
		}
	}
	for r, cmd := range routeCovers {
		if !code[r] {
			t.Errorf("routeCovers names %s, which the code does not have", r)
		}
		if !usageCovers(cmd) {
			t.Errorf("routeCovers: %s -> %q is not in the usage text", r, cmd)
		}
	}
	for r, why := range internalRoutes {
		if !code[r] {
			t.Errorf("internalRoutes names %s, which the code does not have", r)
		}
		if strings.TrimSpace(why) == "" {
			t.Errorf("internalRoutes: %s has no reason", r)
		}
	}
}

// TestInternalCommands checks that each hidden command has a reason and no usage line.
func TestInternalCommands(t *testing.T) {
	for cmd, why := range internalCommands {
		if strings.TrimSpace(why) == "" {
			t.Errorf("internalCommands: %s has no reason", cmd)
		}
		if usageCovers(cmd) {
			t.Errorf("internalCommands: %s is in the usage text", cmd)
		}
	}
}

// cliAccess is Contract/schema/cli-access.json.
type cliAccess struct {
	Actions []struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		CLI     string `json:"cli"`
		Reason  string `json:"reason"`
		ThisMac bool   `json:"thisMac"`
	} `json:"actions"`
}

func readCLIAccess(t *testing.T) cliAccess {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(moduleRoot, "contract/schema/cli-access.json"))
	if err != nil {
		t.Fatal(err)
	}
	var acc cliAccess
	if err := json.Unmarshal(raw, &acc); err != nil {
		t.Fatal(err)
	}
	return acc
}

// TestThisMacActionsMatchTheCatalog: appcall.ThisMac holds the actions that the catalog marks with thisMac. A daemon
// with no app keeps these actions on its Mac.
func TestThisMacActionsMatchTheCatalog(t *testing.T) {
	var want []string
	for _, a := range readCLIAccess(t).Actions {
		if a.ThisMac {
			want = append(want, a.ID)
		}
	}
	got := make([]string, 0, len(appcall.ThisMac))
	for id := range appcall.ThisMac {
		got = append(got, id)
	}
	sort.Strings(want)
	sort.Strings(got)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("appcall.ThisMac %v, catalog %v", got, want)
	}
}

func TestAppActionParity(t *testing.T) {
	acc := readCLIAccess(t)
	if len(acc.Actions) < 100 {
		t.Fatalf("only %d actions in cli-access.json", len(acc.Actions))
	}
	lits := goLiterals(t, "cmd/oversire", "ci")
	have := map[string]string{}
	for _, a := range acc.Actions {
		have[a.ID] = a.CLI
		switch a.CLI {
		case "allowed", "humanOnly":
			cmd, covered := appCovers[a.ID]
			switch {
			case !covered:
				t.Errorf("%s runs from the CLI, but has no command. Add the command and coverAction.", a.ID)
			default:
				if !usageCovers(cmd) {
					t.Errorf("appCovers: %s -> %q is not in the usage text", a.ID, cmd)
				}
				if _, built := builtIDs[a.ID]; !lits[a.ID] && !built {
					t.Errorf("%s is in appCovers, but no string literal in cmd/oversire or ci holds it (add it to builtIDs when the CLI builds it)", a.ID)
				}
			}
		case "excluded":
			if _, covered := appCovers[a.ID]; covered {
				t.Errorf("%s is excluded, but it is in appCovers", a.ID)
			}
			if strings.HasPrefix(a.Reason, "gap:") || strings.TrimSpace(a.Reason) == "" {
				t.Errorf("%s is excluded with the reason %q. Give it a command, or a real reason.", a.ID, a.Reason)
			}
		default:
			t.Errorf("%s has the cli value %q", a.ID, a.CLI)
		}
	}
	for id := range appCovers {
		if c := have[id]; c != "allowed" && c != "humanOnly" {
			t.Errorf("appCovers names %s, which is not allowed or humanOnly in cli-access.json", id)
		}
	}
	for id := range builtIDs {
		if _, ok := appCovers[id]; !ok {
			t.Errorf("builtIDs names %s, which is not in appCovers", id)
		}
	}
}

// TestUsageKeepsGolden checks that each line of testdata/usage.golden is still in the usage text, in the same order.
// A family sub-item adds lines freely. A changed line needs a change of the golden file in the same commit.
func TestUsageKeepsGolden(t *testing.T) {
	f, err := os.Open("testdata/usage.golden")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	have := strings.Split(usageText(), "\n")
	i := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		for i < len(have) && have[i] != sc.Text() {
			i++
		}
		if i == len(have) {
			t.Fatalf("the usage text lost or moved the line %q (change testdata/usage.golden when this is on purpose)", sc.Text())
		}
		i++
	}
}

func TestFamilyUsageNamesTheFamily(t *testing.T) {
	for name, f := range families {
		usage := f.usageLines()
		if usage == "" {
			continue
		}
		ok := false
		for _, line := range strings.Split(usage, "\n") {
			if strings.HasPrefix(line, "  oversire "+name+" ") || line == "  oversire "+name {
				ok = true
			}
		}
		if !ok {
			t.Errorf("the usage of the family %s has no line for %q", name, "oversire "+name)
		}
		if !strings.HasSuffix(usage, "\n") {
			t.Errorf("the usage of the family %s does not end with a new line", name)
		}
	}
}

func TestFamilyDispatch(t *testing.T) {
	var nilRun []string
	for name, f := range families {
		if f.run == nil {
			nilRun = append(nilRun, name)
		}
	}
	sort.Strings(nilRun)
	if want := []string{"digest", "ticket", "visor"}; !slices.Equal(nilRun, want) {
		t.Errorf("families with no run: %v, want %v (main() runs these before dispatch)", nilRun, want)
	}

	var got []string
	addFamily(family{name: "zz-test", order: -1, usage: "  oversire zz-test now\n", run: func(_ *cli, _ context.Context, args []string) error {
		got = args
		return nil
	}})
	defer delete(families, "zz-test")
	c, _, _ := testCLI(t, "")
	if err := c.dispatch(context.Background(), []string{"zz-test", "a", "b"}); err != nil || !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("dispatch: err %v, args %v", err, got)
	}
	if !strings.Contains(usageText(), "oversire zz-test now") {
		t.Error("the usage text has no line of the new family")
	}
	if err := c.dispatch(context.Background(), []string{"zz-nothing"}); err == nil || !strings.Contains(err.Error(), `unknown command "zz-nothing"`) {
		t.Errorf("unknown command: %v", err)
	}

	for _, dup := range []family{{name: "zz-test", order: -2}, {name: "zz-other", order: -1}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("addFamily(%s, %d) did not panic", dup.name, dup.order)
				}
			}()
			addFamily(dup)
		}()
	}
}
