package cli

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/groom"
)

const itemUsage = `usage:
  oversire item list [--project P] [--epic E] [--group G[,G]] [--mine] [--label L] [--text T] [--created-since DATE] [--updated-since D] [--limit N] [--offset N]
  oversire item search <text> [--project P] [--limit N]
  oversire item show <KEY>... [--project P] [--full]
  oversire item history <KEY> [--limit N]
  oversire item create --project P --title T [--body-file F|-] [--status S] [--priority X] [--parent KEY] [--label L]... [--epic E]
                       [--start DATE] [--due DATE] [--estimate E] [--worktree DIR|here] [--share-parent-group] [--make-group]
  oversire item bind <KEY> [--worktree DIR|here] [--share-parent-group]
  oversire item edit <KEY> [--title T] [--body-file F|-] [--start DATE] [--due DATE] [--estimate E]
  oversire item status <KEY>... <status> [--force] [--sub-items]
  oversire item start <KEY>...
  oversire item done <KEY>... [--force] [--sub-items]
  oversire item reopen <KEY>
  oversire item assign <KEY> --me | PERSON... | --none
  oversire item priority <KEY> <name>
  oversire item label <KEY> --add|--remove|--set NAME... | --none
  oversire item areas <KEY> AREA... | --none
  oversire item comment <KEY> --body-file F|-
  oversire item relate <KEY> (--blocks|--blocked-by|--relates-to|--duplicate-of OTHER)... [--remove]
  oversire item parent <KEY> <PARENT|none>
  oversire item link <KEY> <URL> [--title T]
  oversire item attach <KEY> <FILE>... [--name N]
  oversire item edit <KEY> --revision N (--title T | --body-file F|-)
  oversire item attachment ls KEY... | get KEY ID --out FILE | rm KEY ID
  oversire item comments KEY...
  oversire item comment edit KEY ID --body-file F|- | rm KEY ID
  oversire item links KEY...
  oversire item unlink KEY URL
  oversire item archive KEY... [--undo]
  oversire item delete|restore KEY...
  oversire item batch [FILE|-] [--id ID] [--dry-run]
  oversire item context <KEY>
  oversire item catch-up <KEY> [--recap]
  oversire item confirm <KEY> ID
  oversire item seen <KEY>
  oversire item usage <KEY> [--tree] [--by phase|agent|model|session|day] [--since D] [--until D] [--cost] [--list] [--json]
` + itemTimeLine + `
` + itemTimeTieLine + `
` + itemTimeUntieLine + `
` + itemTimeUntiedLine + `
  oversire item favorite <KEY> [--off]
  oversire item read <KEY>
  oversire item epic <KEY> <EPIC|none>
  oversire item close-sub-items <KEY> [--only KEY]...
  oversire item send <KEY>|--epic EPIC [ID]
  oversire item drop-change <KEY>|--epic EPIC <ID>
Each command takes --json, --harness H and --session ID, and --project P for a bare item number.
The status is an id, a name, or one of todo, progress, review, blocked, done. A group is one of the same words.
--sub-items sets the open sub-items to the same status. --force closes a parent and keeps its sub-items open.
An area has at most 32 lower-case letters, digits or hyphens. An item has at most 6 areas.
A DATE is YYYY-MM-DD. For --start, --due and --estimate, none removes the value. The estimate uses the units of the tracker, for example S, M, L or XL.
--created-since leaves out an item with no creation time.
item list shows the loaded items. With --project of an OverSire project, or with --updated-since, it also shows all closed
	items of OverSire, the newest first. --offset gives the next page.
item show and item context also take the old address of a moved ticket. item show gives the revision.
--updated-since takes a DATE or an RFC 3339 time. --full implies --json and adds the parts of the item page.
draft writes nothing to the tracker. image takes --intake INTAKE --project P for a picture of an intake item.
--worktree sets the fixed worktree folder of the item: a path, a template with {key} (default .wt/{key}), or here for the
working folder. --share-parent-group puts a sub-item in the group of its parent. --make-group makes the folder on this Mac.
--body-file - reads the text from stdin. The text has at most 1 MB.
A file has at most 100 MB, for a linked tracker 10 MB. --name goes with one file.
With more keys, or more relation flags, each run sends one item.batch and prints what each call did.
context shows all that OverSire knows about the item. favorite adds the item to Favorites; --off removes it. read clears the unread mark.
epic puts the item in an epic (the short ID, id, key or title), or takes it out with none.
close-sub-items sets the open sub-items to done and keeps the parent open. --only limits the list to these keys. A human runs read and close-sub-items, not an agent.
A change of a Plane or Big Timer item or epic that the tracker does not have yet shows in item show or epic show. send
sends such changes now. With ID it also tries a refused change again. drop-change deletes such a change.
batch reads JSON from a file or stdin: a list of calls, or {"id", "calls"}. A call is {"action", "args", "as"}, and "@name"
in the args of a later call is what the call with that "as" made. "bodyFile" in the args gives the body from a file,
and "files" of item.attach can be a list of paths. A path is next to the batch file. With no --id, the id comes from
the calls and the session: the same command changes nothing a second time. A project in OverSire makes all calls or
none. A linked tracker makes them one after the other.
The daemon runs the command.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

const (
	maxBodyBytes   = 1 << 20
	maxAttachBytes = 10 << 20
	maxAreas       = 6
)

// areaName is the pattern of contract/schema/suggestion.json.
var areaName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// stringsFlag is a flag that you can repeat.
type stringsFlag []string

func (s *stringsFlag) String() string { return strings.Join(*s, ",") }

func (s *stringsFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// itemFlags are the flags of the item commands. A command registers only its own flags.
type itemFlags struct {
	title, bodyFile, status, priority, parent, epic string
	group, label, text, name                        string
	start, due, estimate, createdSince              string
	updatedSince                                    string
	labels                                          stringsFlag
	limit, offset                                   int
	mine, force, me, none, remove                   bool
	add, set, subItems                              bool
	worktree                                        string
	shareParentGroup, makeGroup                     bool
	off, dryRun                                     bool
	revision                                        int64
	id                                              string
	only                                            stringsFlag
	blocks, blockedBy, relatesTo, duplicateOf       stringsFlag
}

func (it *itemFlags) register(fs *flag.FlagSet, sub string) {
	switch sub {
	case "list", "search", "history", "batch":
		it.registerQuery(fs, sub)
	case "create", "bind", "edit", "comment", "link", "attach":
		it.registerContent(fs, sub)
	default:
		it.registerChange(fs, sub)
	}
}

// registerQuery adds the flags of the commands that read, and of batch.
func (it *itemFlags) registerQuery(fs *flag.FlagSet, sub string) {
	switch sub {
	case "list":
		fs.StringVar(&it.epic, "epic", "", "only the members of the epic: the short ID, id or title")
		fs.StringVar(&it.group, "group", "", "todo, progress, review, blocked or done; separate with commas")
		fs.BoolVar(&it.mine, "mine", false, "only the items that are assigned to you")
		fs.StringVar(&it.label, "label", "", "a label name")
		fs.StringVar(&it.text, "text", "", "words in the key, title or body")
		fs.StringVar(&it.createdSince, "created-since", "", "only loaded items made on this day or later, as YYYY-MM-DD")
		fs.StringVar(&it.updatedSince, "updated-since", "", "the items that changed from this day or time on")
		fs.IntVar(&it.limit, "limit", 0, "at most this many items")
		fs.IntVar(&it.offset, "offset", 0, "leave out this many items, for the next page")
	case "search":
		fs.IntVar(&it.limit, "limit", 0, "at most this many results")
	case "history":
		fs.IntVar(&it.limit, "limit", 0, "at most this many entries, the newest")
	case "batch":
		fs.StringVar(&it.id, "id", "", "the id of the batch, 8 to 64 characters")
		fs.BoolVar(&it.dryRun, "dry-run", false, "do the checks and change nothing")
	}
}

// registerContent adds the flags of the commands that send text or files.
func (it *itemFlags) registerContent(fs *flag.FlagSet, sub string) {
	switch sub {
	case "create":
		fs.StringVar(&it.title, "title", "", "the title")
		fs.StringVar(&it.bodyFile, "body-file", "", "the Markdown description: a file, or - for stdin")
		fs.StringVar(&it.status, "status", "", "a status name, id or category word")
		fs.StringVar(&it.priority, "priority", "", "a priority name")
		fs.StringVar(&it.parent, "parent", "", "the key of the parent item")
		fs.Var(&it.labels, "label", "a label name; repeat for more")
		fs.StringVar(&it.epic, "epic", "", "the short ID, id or title of the epic")
		it.registerSchedule(fs)
		it.registerWorktree(fs)
		fs.BoolVar(&it.makeGroup, "make-group", false, "make the worktree folder on this Mac")
	case "bind":
		it.registerWorktree(fs)
	case "edit":
		fs.StringVar(&it.title, "title", "", "the new title")
		fs.StringVar(&it.bodyFile, "body-file", "", "the new Markdown description: a file, or - for stdin")
		fs.Int64Var(&it.revision, "revision", 0, "the revision that you read")
		it.registerSchedule(fs)
	case "comment":
		fs.StringVar(&it.bodyFile, "body-file", "", "the Markdown comment: a file, or - for stdin")
	case "link":
		fs.StringVar(&it.title, "title", "", "the link title")
	case "attach":
		fs.StringVar(&it.name, "name", "", "the file name in the tracker")
	}
}

// registerChange adds the flags of the commands that change the state of an item.
func (it *itemFlags) registerChange(fs *flag.FlagSet, sub string) {
	switch sub {
	case "send", "drop-change":
		fs.StringVar(&it.epic, "epic", "", "the short ID or id of an epic, in place of KEY")
	case "status", "done":
		fs.BoolVar(&it.force, "force", false, "close a parent that has open sub-items")
		fs.BoolVar(&it.subItems, "sub-items", false, "set the open sub-items to the same status")
	case "label":
		fs.BoolVar(&it.add, "add", false, "add the labels and keep the others")
		fs.BoolVar(&it.remove, "remove", false, "remove the labels and keep the others")
		fs.BoolVar(&it.set, "set", false, "set exactly these labels")
		fs.BoolVar(&it.none, "none", false, "remove all labels")
	case "areas":
		fs.BoolVar(&it.none, "none", false, "remove all areas")
	case "assign":
		fs.BoolVar(&it.me, "me", false, "add yourself and keep the others")
		fs.BoolVar(&it.none, "none", false, "remove all assignees")
	case "relate":
		fs.BoolVar(&it.remove, "remove", false, "remove the relation")
		for name, v := range map[string]*stringsFlag{"blocks": &it.blocks, "blocked-by": &it.blockedBy, "relates-to": &it.relatesTo, "duplicate-of": &it.duplicateOf} {
			fs.Var(v, name, "the key of the other item; repeat for more")
		}
	case "favorite":
		fs.BoolVar(&it.off, "off", false, "remove the item from Favorites")
	case "close-sub-items":
		fs.Var(&it.only, "only", "close only this sub-item; repeat for more")
	}
}

func (it *itemFlags) registerWorktree(fs *flag.FlagSet) {
	fs.StringVar(&it.worktree, "worktree", "", "the worktree folder: a path, a template with {key}, or here")
	fs.BoolVar(&it.shareParentGroup, "share-parent-group", false, "work in the group of the parent item")
}

// worktreeArgs adds the worktree args. here and an absolute path are on this Mac, so they also send the machine.
// The daemon reads a worktree that starts with a slash as absolute. filepath.IsAbs says no to /work/acme-1 on Windows.
func (it *itemFlags) worktreeArgs(c *CLI, a map[string]any) error {
	w := it.worktree
	if strings.EqualFold(w, "here") {
		wd, err := c.workdir()
		if err != nil {
			return err
		}
		w = wd
	}
	if w != "" {
		a["worktree"] = w
		if filepath.IsAbs(w) || strings.HasPrefix(w, "/") {
			if err := c.refuseFolder(); err != nil {
				return err
			}
			a["machine"] = c.machine()
		}
	}
	if it.shareParentGroup {
		a["shareParentGroup"] = true
	}
	return nil
}

func (it *itemFlags) registerSchedule(fs *flag.FlagSet) {
	fs.StringVar(&it.start, "start", "", "the start day as YYYY-MM-DD, or none")
	fs.StringVar(&it.due, "due", "", "the due day as YYYY-MM-DD, or none")
	fs.StringVar(&it.estimate, "estimate", "", "the estimate in the units of the tracker, or none")
}

// day checks a DATE flag: YYYY-MM-DD, or none when the flag allows it.
func day(flagName, v string, allowNone bool) error {
	if allowNone && strings.EqualFold(v, "none") {
		return nil
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return fmt.Errorf("--%s must be a date as YYYY-MM-DD", flagName)
	}
	return nil
}

// schedule puts the set date and estimate flags into the args of the action.
func (it *itemFlags) schedule(a map[string]any, allowNone bool) error {
	for _, d := range []struct{ flag, arg, v string }{{"start", "startDate", it.start}, {"due", "dueDate", it.due}} {
		if d.v == "" {
			continue
		}
		if err := day(d.flag, d.v, allowNone); err != nil {
			return err
		}
		a[d.arg] = strings.ToLower(d.v)
	}
	if it.estimate != "" {
		a["estimate"] = it.estimate
	}
	return nil
}

// item runs `oversire item <sub>`.
func (c *CLI) item(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &ExitError{2, errors.New(itemUsage)}
	}
	if args[0] == "comment" && len(args) > 1 && (args[1] == "edit" || args[1] == "rm") {
		return c.itemParts(ctx, args[0], args[1:])
	}
	switch args[0] {
	case "attachment", "comments", "links", "unlink", "archive", "delete", "restore":
		return c.itemParts(ctx, args[0], args[1:])
	case "show":
		return c.itemShow(ctx, args[1:])
	case "usage":
		return c.itemTokens(ctx, args[1:])
	case "catch-up", "confirm", "seen":
		return c.itemPage(ctx, args[0], args[1:])
	case "time":
		return c.itemTime(ctx, args[1:])
	case "draft":
		return c.itemDraft(ctx, args[1:])
	case "image":
		return c.itemImage(ctx, args[1:])
	case "list", "search", "history", "create", "bind", "edit", "status", "start", "done", "reopen", "assign", "priority", "label", "areas", "comment", "relate", "parent", "link", "attach", "batch", "context", "favorite", "read", "epic", "close-sub-items",
		"send", "drop-change":
		return c.itemSub(ctx, args[0], args[1:])
	}
	return &ExitError{2, fmt.Errorf("unknown item command %q\n%s", args[0], itemUsage)}
}

func (c *CLI) itemShow(ctx context.Context, args []string) error {
	f := c.newAppFlags("item show")
	full := f.fs.Bool("full", false, "all parts of the item page, as JSON")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(itemUsage, err)
	}
	if len(pos) == 0 {
		return f.usage(itemUsage, nil)
	}
	keys := make([]string, len(pos))
	for i, k := range pos {
		if k, err = c.keyOfAddress(ctx, f, k); err != nil {
			return err
		}
		if keys[i], err = itemKey(k, *f.project); err != nil {
			return f.usage(itemUsage, err)
		}
	}
	if len(keys) > 1 {
		return c.showMany(ctx, f, keys, *full)
	}
	key := keys[0]
	if !*f.json && !*full {
		return c.runAction(ctx, f, "item.markdown", map[string]any{"key": key}, c.printMarkdown)
	}
	a := map[string]any{"key": key}
	if *full {
		a["full"] = true
	}
	res, err := c.callAction(ctx, f, "item.get", a)
	if err != nil {
		return err
	}
	if res.Status != app.AppCallOK {
		return &ExitError{1, errors.New(res.Summary)}
	}
	return c.printData(res.Data)
}

// itemCall is one item command: its flags and arguments, and the action call that they make.
type itemCall struct {
	c       *CLI
	f       *appFlags
	it      itemFlags
	pos     []string
	project string
	a       map[string]any
	action  string
	show    func(json.RawMessage) error
	calls   []batchCall
	send    func(context.Context) error // nil sends calls as one batch, or action with a
}

// itemSub runs each item command except show.
func (c *CLI) itemSub(ctx context.Context, sub string, args []string) error {
	ic := &itemCall{c: c, f: c.newAppFlags("item " + sub), a: map[string]any{}}
	ic.it.register(ic.f.fs, sub)
	var err error
	if ic.pos, err = ic.f.parse(args); err != nil {
		return ic.bad(err)
	}
	if *ic.f.project != "" {
		if ic.project, err = groom.NormalProject(*ic.f.project); err != nil {
			return ic.bad(err)
		}
	}
	if err := ic.build(ctx, sub); err != nil {
		return err
	}
	return ic.run(ctx)
}

// build makes the call of sub.
func (ic *itemCall) build(ctx context.Context, sub string) error {
	return map[string]func(context.Context) error{
		"list": ic.list, "history": ic.history, "search": ic.search, "context": ic.context, "batch": ic.batch,
		"create": ic.create, "bind": ic.bind, "edit": ic.edit, "comment": ic.comment, "link": ic.link, "attach": ic.attach,
		"status": ic.status, "done": ic.done, "start": ic.start, "reopen": ic.reopen, "assign": ic.assign,
		"priority": ic.priority, "label": ic.label, "areas": ic.areas, "relate": ic.relate, "parent": ic.parent,
		"favorite": ic.favorite, "read": ic.read, "epic": ic.epic, "close-sub-items": ic.closeSubItems,
		"send": ic.sendChanges, "drop-change": ic.dropChange,
	}[sub](ctx)
}

func (ic *itemCall) run(ctx context.Context) error {
	switch {
	case ic.send != nil:
		return ic.send(ctx)
	case ic.calls != nil:
		// Each run is a change of its own: a new id.
		_, err := ic.c.sendBatch(ctx, ic.f, "cli-"+rand.Text(), ic.calls, false)
		return err
	}
	return ic.c.runAction(ctx, ic.f, ic.action, ic.a, ic.show)
}

func (ic *itemCall) bad(err error) error { return ic.f.usage(itemUsage, err) }

// want checks the count of the positional arguments.
func (ic *itemCall) want(lo, hi int) error {
	if len(ic.pos) < lo || len(ic.pos) > hi {
		return ic.bad(nil)
	}
	return nil
}

// first sets the key from the first positional argument.
func (ic *itemCall) first() error {
	k, err := itemKey(ic.pos[0], ic.project)
	ic.a["key"] = k
	return err
}

// keyed checks the count of the arguments and sets the key from the first one.
func (ic *itemCall) keyed(lo, hi int) error {
	if err := ic.want(lo, hi); err != nil {
		return err
	}
	if err := ic.first(); err != nil {
		return ic.bad(err)
	}
	return nil
}

// each sets the key. With more keys, the batch has one call of the action for each key.
func (ic *itemCall) each(keys []string) error {
	for _, k := range keys {
		key, err := itemKey(k, ic.project)
		if err != nil {
			return ic.bad(err)
		}
		args := maps.Clone(ic.a)
		args["key"] = key
		ic.calls = append(ic.calls, batchCall{Action: ic.action, Args: args})
	}
	if len(ic.calls) == 1 {
		ic.a, ic.calls = ic.calls[0].Args, nil
	}
	return nil
}

func (ic *itemCall) list(context.Context) error {
	if err := ic.want(0, 0); err != nil {
		return err
	}
	it, a := &ic.it, ic.a
	ic.action, ic.show = "item.list", ic.c.printItems
	if ic.project != "" {
		a["project"] = ic.project
	}
	if it.epic != "" {
		a["epic"] = it.epic
	}
	if it.group != "" {
		a["group"] = strings.ToLower(it.group)
	}
	if it.mine {
		a["assignee"] = "me"
	}
	if it.label != "" {
		a["label"] = it.label
	}
	if it.text != "" {
		a["text"] = it.text
	}
	if it.createdSince != "" {
		if err := day("created-since", it.createdSince, false); err != nil {
			return ic.bad(err)
		}
		a["createdSince"] = it.createdSince
	}
	if it.updatedSince != "" {
		a["updatedSince"] = it.updatedSince
	}
	if it.limit > 0 {
		a["limit"] = it.limit
	}
	if it.offset > 0 {
		a["offset"] = it.offset
	}
	return nil
}

func (ic *itemCall) history(context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	ic.action, ic.show = "item.history", ic.c.printHistory
	if ic.it.limit > 0 {
		ic.a["limit"] = ic.it.limit
	}
	return nil
}

func (ic *itemCall) search(context.Context) error {
	if err := ic.want(1, 1); err != nil {
		return err
	}
	ic.action, ic.show = "search.all", ic.c.printSearch
	ic.a["query"] = ic.pos[0]
	if ic.project != "" {
		ic.a["project"] = ic.project
	}
	if ic.it.limit > 0 {
		ic.a["limit"] = ic.it.limit
	}
	return nil
}

func (ic *itemCall) context(ctx context.Context) error {
	if err := ic.want(1, 1); err != nil {
		return err
	}
	var err error
	if ic.pos[0], err = ic.c.keyOfAddress(ctx, ic.f, ic.pos[0]); err != nil {
		return err
	}
	if err := ic.first(); err != nil {
		return ic.bad(err)
	}
	ic.action, ic.show = "work.context", ic.c.printData
	return nil
}

func (ic *itemCall) batch(context.Context) error {
	if err := ic.want(0, 1); err != nil {
		return err
	}
	ic.send = func(ctx context.Context) error {
		return ic.c.itemBatch(ctx, ic.f, cmp.Or(strings.Join(ic.pos, ""), "-"), ic.it.id, ic.it.dryRun)
	}
	return nil
}

func (ic *itemCall) create(ctx context.Context) error {
	if err := ic.want(0, 0); err != nil {
		return err
	}
	it, a := &ic.it, ic.a
	if ic.project == "" || it.title == "" {
		return ic.bad(errors.New("give --project and --title"))
	}
	ic.action, ic.show = "item.create", func(d json.RawMessage) error { return ic.c.printMade(ctx, d) }
	a["project"], a["title"] = ic.project, it.title
	if err := it.worktreeArgs(ic.c, a); err != nil {
		return err
	}
	var err error
	if it.bodyFile != "" {
		if a["body"], err = ic.c.readBody(it.bodyFile); err != nil {
			return err
		}
	}
	if it.parent != "" {
		if a["parent"], err = itemKey(it.parent, ic.project); err != nil {
			return ic.bad(err)
		}
	}
	for k, v := range map[string]string{"status": it.status, "priority": it.priority, "epic": it.epic} {
		if v != "" {
			a[k] = v
		}
	}
	if len(it.labels) > 0 {
		a["labels"] = []string(it.labels)
	}
	if err := it.schedule(a, false); err != nil {
		return ic.bad(err)
	}
	if it.makeGroup {
		ic.send = ic.createWithGroup
	}
	return nil
}

// createWithGroup makes the item, then the worktree folder of its answer.
func (ic *itemCall) createWithGroup(ctx context.Context) error {
	res, err := ic.c.callAction(ctx, ic.f, ic.action, ic.a)
	if err != nil {
		return err
	}
	if res.Status == app.AppCallOK {
		ic.c.makeGroup(res.Data)
	}
	return ic.c.showAction(ic.f, res, ic.show)
}

func (ic *itemCall) bind(ctx context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	ic.action, ic.show = "item.bindWorktree", func(d json.RawMessage) error { return ic.c.printMade(ctx, d) }
	return ic.it.worktreeArgs(ic.c, ic.a)
}

func (ic *itemCall) edit(context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	it, a := &ic.it, ic.a
	if err := it.schedule(a, true); err != nil {
		return ic.bad(err)
	}
	switch {
	case it.bodyFile == "" && len(a) == 1 && it.title == "":
		return ic.bad(errors.New("give --title, --body-file, --start, --due or --estimate"))
	case it.bodyFile == "" && len(a) == 1:
		// A title alone keeps the older call, which an app with no item.edit change still takes.
		ic.action = "item.update"
		a["title"] = it.title
	default:
		ic.action = "item.edit"
		if it.bodyFile != "" {
			var err error
			if a["body"], err = ic.c.readBody(it.bodyFile); err != nil {
				return err
			}
		}
		if it.title != "" {
			a["title"] = it.title
		}
	}
	if it.revision > 0 {
		a["revision"] = it.revision
	}
	return nil
}

func (ic *itemCall) status(context.Context) error {
	if err := ic.want(2, 1<<10); err != nil {
		return err
	}
	last := len(ic.pos) - 1
	return ic.setStatus(ic.pos[:last], ic.pos[last])
}

func (ic *itemCall) done(context.Context) error {
	if err := ic.want(1, 1<<10); err != nil {
		return err
	}
	return ic.setStatus(ic.pos, "done")
}

func (ic *itemCall) setStatus(keys []string, status string) error {
	ic.action = "item.setStatus"
	ic.a["status"], ic.a["force"] = status, ic.it.force
	if ic.it.subItems {
		ic.a["subItems"] = true
	}
	return ic.each(keys)
}

func (ic *itemCall) start(context.Context) error {
	if err := ic.want(1, 1<<10); err != nil {
		return err
	}
	ic.action = "item.start"
	return ic.each(ic.pos)
}

func (ic *itemCall) reopen(context.Context) error {
	ic.action = "item.reopen"
	return ic.keyed(1, 1)
}

func (ic *itemCall) sendChanges(context.Context) error {
	ic.action = "item.sendChanges"
	return ic.unsent(0)
}

func (ic *itemCall) dropChange(context.Context) error {
	ic.action = "item.dropChange"
	return ic.unsent(1)
}

// unsent sets the item or the epic of an unsent change, and the change id. The call needs ids of them.
func (ic *itemCall) unsent(ids int) error {
	rest := ic.pos
	if ic.it.epic != "" {
		if err := ic.want(ids, 1); err != nil {
			return err
		}
		ic.a["epic"] = ic.it.epic
	} else {
		if err := ic.keyed(1+ids, 2); err != nil {
			return err
		}
		rest = rest[1:]
	}
	if len(rest) > 0 {
		ic.a["change"] = rest[0]
	}
	return nil
}

func (ic *itemCall) assign(context.Context) error {
	if err := ic.keyed(1, 1<<10); err != nil {
		return err
	}
	it, people := &ic.it, ic.pos[1:]
	switch {
	case it.me && (it.none || len(people) > 0):
		return ic.bad(errors.New("--me does not go with --none or a person"))
	case it.me:
		ic.action = "item.assignMe"
	case it.none && len(people) > 0:
		return ic.bad(errors.New("--none does not go with a person"))
	case !it.none && len(people) == 0:
		return ic.bad(errors.New("give --me, --none or a person"))
	default:
		ic.action = "item.assign"
		ic.a["people"] = append([]string{}, people...)
	}
	return nil
}

func (ic *itemCall) priority(context.Context) error {
	if err := ic.keyed(2, 2); err != nil {
		return err
	}
	ic.action = "item.setPriority"
	ic.a["priority"] = ic.pos[1]
	return nil
}

func (ic *itemCall) label(context.Context) error {
	if err := ic.keyed(1, 1<<10); err != nil {
		return err
	}
	it, names := &ic.it, ic.pos[1:]
	mode := ""
	for m, on := range map[string]bool{"add": it.add, "remove": it.remove, "set": it.set, "none": it.none} {
		if !on {
			continue
		}
		if mode != "" {
			return ic.bad(errors.New("give only one of --add, --remove, --set and --none"))
		}
		mode = m
	}
	switch {
	case mode == "":
		return ic.bad(errors.New("give --add, --remove, --set or --none"))
	case mode == "none" && len(names) > 0:
		return ic.bad(errors.New("--none does not go with a label"))
	case mode != "none" && len(names) == 0:
		return ic.bad(errors.New("give at least one label"))
	}
	ic.action = "item.setLabels"
	switch mode {
	case "none":
		ic.a["labels"] = []string{}
	case "set":
		ic.a["labels"] = append([]string{}, names...)
	default:
		ic.a[mode] = append([]string{}, names...)
	}
	return nil
}

func (ic *itemCall) areas(context.Context) error {
	if err := ic.keyed(1, 1<<10); err != nil {
		return err
	}
	areas := ic.pos[1:]
	switch {
	case ic.it.none && len(areas) > 0:
		return ic.bad(errors.New("--none does not go with an area"))
	case !ic.it.none && len(areas) == 0:
		return ic.bad(errors.New("give an area or --none"))
	case len(areas) > maxAreas:
		return ic.bad(fmt.Errorf("an item has at most %d areas", maxAreas))
	}
	for _, n := range areas {
		if !areaName.MatchString(n) {
			return ic.bad(fmt.Errorf("the area %q is not valid: use 1 to 32 lower-case letters, digits or hyphens", n))
		}
	}
	ic.action = "item.setAreas"
	ic.a["areas"] = append([]string{}, areas...)
	return nil
}

func (ic *itemCall) comment(context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	if ic.it.bodyFile == "" {
		return ic.bad(errors.New("give --body-file"))
	}
	ic.action = "item.comment"
	var err error
	ic.a["body"], err = ic.c.readBody(ic.it.bodyFile)
	return err
}

func (ic *itemCall) relate(context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	it := &ic.it
	ic.action = "item.relate"
	if it.remove {
		ic.a["remove"] = true
	}
	for _, r := range []struct {
		kind   string
		others stringsFlag
	}{{"blocks", it.blocks}, {"blockedBy", it.blockedBy}, {"relatesTo", it.relatesTo}, {"duplicate", it.duplicateOf}} {
		for _, other := range r.others {
			args := maps.Clone(ic.a)
			var err error
			if args["other"], err = itemKey(other, ic.project); err != nil {
				return ic.bad(err)
			}
			args["kind"] = r.kind
			ic.calls = append(ic.calls, batchCall{Action: ic.action, Args: args})
		}
	}
	switch len(ic.calls) {
	case 0:
		return ic.bad(errors.New("give --blocks, --blocked-by, --relates-to or --duplicate-of"))
	case 1:
		ic.a, ic.calls = ic.calls[0].Args, nil
	}
	return nil
}

func (ic *itemCall) parent(context.Context) error {
	if err := ic.keyed(2, 2); err != nil {
		return err
	}
	ic.action = "item.update"
	ic.a["parent"] = ""
	if strings.ToLower(ic.pos[1]) == "none" {
		return nil
	}
	var err error
	if ic.a["parent"], err = itemKey(ic.pos[1], ic.project); err != nil {
		return ic.bad(err)
	}
	return nil
}

func (ic *itemCall) link(context.Context) error {
	if err := ic.keyed(2, 2); err != nil {
		return err
	}
	if u, err := url.Parse(ic.pos[1]); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ic.bad(errors.New("give an http or https URL"))
	}
	ic.action = "item.link"
	ic.a["url"] = ic.pos[1]
	if ic.it.title != "" {
		ic.a["title"] = ic.it.title
	}
	return nil
}

func (ic *itemCall) attach(ctx context.Context) error {
	if err := ic.keyed(2, 1<<10); err != nil {
		return err
	}
	it, pos := &ic.it, ic.pos
	if it.name != "" && len(pos) > 2 {
		return ic.bad(errors.New("--name goes with one file"))
	}
	ic.action = "item.attach"
	// One small file goes in the call, which each daemon takes. Else the bytes go up first.
	if st, err := os.Stat(pos[1]); len(pos) == 2 && (err != nil || st.Size() <= maxAttachBytes) {
		if ic.a, err = readAttachment(ic.a, pos[1], cmp.Or(it.name, filepath.Base(pos[1]))); err != nil {
			return &ExitError{2, err}
		}
		return nil
	}
	var files []map[string]any
	for _, path := range pos[1:] {
		file, err := ic.c.uploadFile(ctx, path, cmp.Or(it.name, filepath.Base(path)))
		if err != nil {
			return err
		}
		files = append(files, file)
	}
	ic.a["files"] = files
	return nil
}

func (ic *itemCall) favorite(context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	ic.action = "item.favorite"
	ic.a["on"] = !ic.it.off
	return nil
}

func (ic *itemCall) read(context.Context) error {
	ic.action = "item.markRead"
	return ic.keyed(1, 1)
}

func (ic *itemCall) epic(context.Context) error {
	if err := ic.keyed(2, 2); err != nil {
		return err
	}
	ic.action = "item.setEpic"
	ic.a["epic"] = ic.pos[1]
	return nil
}

func (ic *itemCall) closeSubItems(context.Context) error {
	if err := ic.keyed(1, 1); err != nil {
		return err
	}
	ic.action = "item.closeSubItems"
	if len(ic.it.only) == 0 {
		return nil
	}
	keys := make([]string, len(ic.it.only))
	for i, k := range ic.it.only {
		var err error
		if keys[i], err = itemKey(k, ic.project); err != nil {
			return ic.bad(err)
		}
	}
	ic.a["keys"] = keys
	return nil
}

// readBody reads the text of --body-file: a file, or - for stdin.
func (c *CLI) readBody(path string) (string, error) {
	r := c.in
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return "", &ExitError{2, err}
		}
		defer file.Close()
		r = file
	}
	b, err := io.ReadAll(io.LimitReader(r, maxBodyBytes+1))
	switch {
	case err != nil:
		return "", &ExitError{2, err}
	case len(b) > maxBodyBytes:
		return "", &ExitError{2, errors.New("the body has more than 1 MB")}
	case strings.TrimSpace(string(b)) == "":
		return "", &ExitError{2, errors.New("the body is empty")}
	}
	return string(b), nil
}

// readAttachment adds the name, the media type and the base64 bytes of the file to the args of item.attach.
func readAttachment(a map[string]any, path, name string) (map[string]any, error) {
	st, err := os.Stat(path)
	switch {
	case err != nil:
		return nil, err
	case st.IsDir():
		return nil, fmt.Errorf("%s is a folder", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	a["name"], a["mimeType"], a["data"] = name, mediaType(name, b), base64.StdEncoding.EncodeToString(b)
	return a, nil
}

// mediaType is the type of a file by its name, else by its first bytes.
func mediaType(name string, head []byte) string {
	typ := mime.TypeByExtension(filepath.Ext(name))
	if typ == "" {
		typ = http.DetectContentType(head)
	}
	if m, _, err := mime.ParseMediaType(typ); err == nil {
		typ = m
	}
	return typ
}

func tooLarge(size, limit int64) error {
	return fmt.Errorf("The file has %d MB. The limit is %d MB.", (size+1<<20-1)>>20, limit>>20)
}

// itemKey gives the normal key. With a project, a bare number N gives P-N.
func itemKey(arg, project string) (string, error) {
	if project == "" {
		return session.NormalKey(arg)
	}
	p, err := groom.NormalProject(project)
	if err != nil {
		return "", err
	}
	n := strings.TrimSpace(arg)
	if n != "" && strings.Trim(n, "0123456789") == "" {
		n = p + "-" + n
	}
	k, err := session.NormalKey(n)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(k, p+"-") {
		return "", fmt.Errorf("the key is not in project %s", p)
	}
	return k, nil
}

// printMarkdown writes the Markdown of the item, then the note of the app when it has one.
func (c *CLI) printMarkdown(data json.RawMessage) error {
	var d struct{ Markdown, CommentsNote string }
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	fmt.Fprintf(c.out, "\n%s", d.Markdown)
	if !strings.HasSuffix(d.Markdown, "\n") {
		fmt.Fprintln(c.out)
	}
	if d.CommentsNote != "" {
		fmt.Fprintf(c.out, "\n%s\n", d.CommentsNote)
	}
	return nil
}

// made is the answer data of item.create and item.bindWorktree.
type made struct {
	Key      string
	Worktree *struct{ Group, Machine, Branch, Parent, Dir string }
}

// makeGroup makes the bound folder of the answer when it is on this Mac and is not a git checkout.
func (c *CLI) makeGroup(data json.RawMessage) {
	var d made
	if json.Unmarshal(data, &d) != nil || d.Worktree == nil || d.Worktree.Dir == "" || !strings.EqualFold(d.Worktree.Machine, c.machine()) {
		return
	}
	if _, err := os.Stat(filepath.Join(d.Worktree.Dir, ".git")); err == nil {
		return
	}
	if err := os.MkdirAll(d.Worktree.Dir, 0o755); err != nil {
		fmt.Fprintf(c.out, "Could not make %s: %v\n", d.Worktree.Dir, err)
	}
}

func (c *CLI) printKey(data json.RawMessage) error {
	var d struct{ Key string }
	if json.Unmarshal(data, &d) == nil && d.Key != "" {
		fmt.Fprintln(c.out, "Key: "+d.Key)
	}
	return nil
}

// printMade prints the key, then the worktree lines, then the links.
func (c *CLI) printMade(ctx context.Context, data json.RawMessage) error {
	var d made
	if json.Unmarshal(data, &d) != nil {
		return nil
	}
	if d.Key != "" {
		fmt.Fprintln(c.out, "Key: "+d.Key)
	}
	if w := d.Worktree; w != nil {
		fmt.Fprintf(c.out, "Worktree: %s on %s\n", w.Group, w.Machine)
		if w.Branch != "" {
			fmt.Fprintln(c.out, "Branch: "+w.Branch)
		}
		if w.Parent != "" {
			fmt.Fprintln(c.out, "Review in: "+w.Parent)
		}
	}
	if dc, err := c.daemonClient(); err == nil && d.Key != "" {
		c.printLinks(ctx, dc, fleet.LinkPath{Route: "item/" + d.Key})
	}
	return nil
}

func (c *CLI) printItems(data json.RawMessage) error {
	var d struct {
		Items []struct {
			Key, Title, Status string
			Assignees          []string
			DueDate, Estimate  string
		}
		Total int
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(d.Items) == 0 {
		return nil
	}
	hasDue, hasEstimate := false, false
	for _, i := range d.Items {
		hasDue = hasDue || i.DueDate != ""
		hasEstimate = hasEstimate || i.Estimate != ""
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	head, cols := "KEY\tSTATUS\tASSIGNEES", "%s\t%s\t%s"
	if hasDue {
		head, cols = head+"\tDUE", cols+"\t%s"
	}
	if hasEstimate {
		head, cols = head+"\tEST", cols+"\t%s"
	}
	fmt.Fprintln(tw, head+"\tTITLE")
	for _, i := range d.Items {
		row := []any{i.Key, dash(i.Status), dash(strings.Join(i.Assignees, ","))}
		if hasDue {
			row = append(row, dash(i.DueDate))
		}
		if hasEstimate {
			row = append(row, dash(i.Estimate))
		}
		fmt.Fprintf(tw, cols+"\t%s\n", append(row, i.Title)...)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if d.Total > len(d.Items) {
		fmt.Fprintf(c.out, "Showing %d of %d.\n", len(d.Items), d.Total)
	}
	return nil
}

// printHistory prints one line for each entry of item.history: day, time, actor, text.
func (c *CLI) printHistory(data json.RawMessage) error {
	var d struct {
		Entries []struct {
			At    time.Time
			Actor string
			Text  string
		}
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, e := range d.Entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", e.At.Local().Format("2006-01-02 15:04"), dash(e.Actor), e.Text)
	}
	return tw.Flush()
}

// printSearch prints only the items. A result of a linked tracker can have no status.
func (c *CLI) printSearch(data json.RawMessage) error {
	var d struct {
		Items []struct{ Key, Title, Status string }
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(d.Items) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tSTATUS\tTITLE")
	for _, i := range d.Items {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", i.Key, i.Status, i.Title)
	}
	return tw.Flush()
}

// itemHelp is the part of the main usage text for item.
const itemHelp = `  oversire item list [--project P] [--epic E] [--group G[,G]] [--mine] [--label L] [--text T] [--limit N] [--offset N]
                                                       list the loaded items, or all members of an epic
  oversire item list --updated-since D                 list the items that changed from D, a day or an RFC 3339 time
  oversire item search <text> [--project P] [--limit N]  search the items of the trackers
  oversire item show <KEY>... [--project P]            print the items and their comments as Markdown
  oversire item show <KEY> --full --json               print all parts of the item page
  oversire item history <KEY> [--limit N]              show the history of an item
  oversire item draft [--title T] [--body-file F|-] [--tidy] [--key KEY] [--project P]
                                                       with AI, draft a title, fields and project, or tidy a description
  oversire item image <KEY> ID --out FILE              save a picture of an item
  oversire item create --project P --title T [--body-file F|-] [--status S] [--priority X] [--parent KEY] [--label L]... [--epic E]
                                                       make an item and print its key
  oversire item bind <KEY> [--worktree DIR|here] [--share-parent-group]
                                                       bind the item to a worktree group
  oversire item edit <KEY> [--title T] [--body-file F|-]  change the title or the description
  oversire item status <KEY>... <status> [--force] [--sub-items]  set the status: id, name, todo, progress, review, blocked or done
  oversire item start <KEY>...                         set the items in progress and assign them to you
  oversire item done <KEY>... [--force] [--sub-items]  set the items to done
  oversire item reopen <KEY>                           move a done item back to in progress
  oversire item assign <KEY> --me | PERSON... | --none  add you, set the assignees, or remove all
  oversire item priority <KEY> <name>                  set the priority
  oversire item label <KEY> --add|--remove|--set NAME... | --none  add, remove or set the labels, by name
  oversire item areas <KEY> AREA... | --none           set the code areas (at most 6)
  oversire item comment <KEY> --body-file F|-          add a Markdown comment
  oversire item relate <KEY> (--blocks|--blocked-by|--relates-to|--duplicate-of OTHER)... [--remove]
                                                       add or remove a relation
  oversire item parent <KEY> <PARENT|none>             set or remove the parent
  oversire item link <KEY> <URL> [--title T]           add a web link
  oversire item attach <KEY> <FILE>... [--name N]      upload files (100 MB, for a linked tracker 10 MB)
  oversire item edit <KEY> --revision N ...            fail when the title or the description changed after revision N
  oversire item attachment ls KEY... | get KEY ID --out FILE | rm KEY ID
                                                       list, save or remove the files of an item
  oversire item comments KEY...                        list the comments with their ids
  oversire item comment edit KEY ID --body-file F|- | rm KEY ID
                                                       change or remove a comment
  oversire item links KEY...                           list the web links
  oversire item unlink KEY URL                         remove a web link
  oversire item archive KEY... [--undo]                hide items from the lists, or bring them back
  oversire item delete|restore KEY...                  delete an item, or bring it back in 30 days
  oversire item batch [FILE|-] [--id ID] [--dry-run]   make many changes in one call
  oversire item context <KEY>                          show all that OverSire knows about the item
  oversire item catch-up <KEY> [--recap]               show where the item stands; --recap adds AI text
  oversire item confirm <KEY> ID                       confirm one agent choice of the recap
  oversire item seen <KEY>                             set your last look at the item
  oversire item usage <KEY> [--tree] [--by phase|agent|model|session|day] [--since D] [--until D] [--cost] [--list] [--json]
                                                       show the tokens of an item by phase
` + itemTimeLine + `
                                                       show the agent time of an item: model, machine, remote, you, tools
` + itemTimeTieLine + `
                                                       tie the time of a session, or one agent of it, to an item by hand
` + itemTimeUntieLine + `
                                                       remove the manual tie; the inferred rules tie the time again
` + itemTimeUntiedLine + `
                                                       list the sessions with the most untied agent time
  oversire item favorite <KEY> [--off]                 add the item to Favorites, or remove it
  oversire item read <KEY>                             clear the unread mark (a human only)
  oversire item epic <KEY> <EPIC|none>                 put the item in an epic, or take it out
  oversire item close-sub-items <KEY> [--only KEY]...  set the open sub-items to done (a human only)
  oversire item send <KEY>|--epic EPIC [ID]            send the changes that the tracker does not have yet
  oversire item drop-change <KEY>|--epic EPIC <ID>     delete a change that the tracker does not have
`
