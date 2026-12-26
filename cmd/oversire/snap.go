package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/settings"
)

const snapUsage = `usage:
  oversire snap add FILE|- [--basket ID] [--project P] [--json]
  oversire snap ls [--json]
  oversire snap show ID [--json]
  oversire snap export ID DIR
  oversire snap set ID --file F|-
  oversire snap rm ID
  oversire snap send ID [--to intake|agent|item|session] [--key K] [--session S] [--json]
A basket holds the screenshots of one request on the home. add puts a PNG or a JPEG into the open basket of the
project. export writes each screenshot with its crop and its marks. set replaces the project, the notes, the crops
and the marks with a JSON file of the shape of contract/schema/snap.json (SnapSet). send with no --to uses the send
mode of the settings. A person only can send to agent and to session.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`

const snapHelp = `  oversire snap add FILE|- [--basket ID] [--project P] [--json]
  oversire snap ls|show ID|export ID DIR|set ID --file F|rm ID
  oversire snap send ID [--to intake|agent|item|session] [--key K] [--session S] [--json]
                                                       the screenshot baskets, and send one
`

func (c *cli) snap(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("snap", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	basket := fs.String("basket", "", "the basket of the screenshot")
	project := fs.String("project", "", "the project of the screenshot")
	file := fs.String("file", "", "the JSON file of set")
	to := fs.String("to", "", "intake, agent, item or session")
	key := fs.String("key", "", "the item of --to item")
	session := fs.String("session", "", "the session of --to session")
	words, err := parseMixed(fs, args, snapUsage)
	if err != nil {
		return err
	}
	usage := &exitError{2, errors.New(snapUsage)}
	if len(words) == 0 {
		return usage
	}
	sub, rest := words[0], words[1:]
	id := ""
	if len(rest) > 0 {
		id = "/v1/snaps/" + url.PathEscape(rest[0])
	}
	want, known := map[string]int{"add": 1, "ls": 0, "show": 1, "export": 2, "set": 1, "rm": 1, "send": 1}[sub]
	if !known || len(rest) != want || sub == "set" && *file == "" {
		return usage
	}
	switch sub {
	case "add":
		return c.snapAdd(ctx, rest[0], url.Values{"basket": {*basket}, "project": {*project}}, *asJSON)
	case "ls":
		return c.snapList(ctx, *asJSON)
	case "show":
		return c.snapShow(ctx, id, *asJSON)
	case "export":
		return c.snapExport(ctx, id, rest[1])
	case "set":
		return c.snapSet(ctx, id, *file)
	case "rm":
		if err := c.daemonCall(ctx, http.MethodDelete, id, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "Removed %s.\n", rest[0])
		return nil
	default:
		return c.snapSend(ctx, id, snap.SnapSend{To: settings.SnapTarget(*to), Key: *key, Session: *session}, *asJSON)
	}
}

func (c *cli) snapList(ctx context.Context, asJSON bool) error {
	var list snap.SnapList
	if err := c.daemonCall(ctx, http.MethodGet, "/v1/snaps", nil, &list); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(list)
	}
	c.printSnaps(list)
	return nil
}

func (c *cli) snapShow(ctx context.Context, path string, asJSON bool) error {
	var k snap.SnapBasket
	if err := c.daemonCall(ctx, http.MethodGet, path, nil, &k); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(k)
	}
	fmt.Fprintf(c.out, "%s\t%s\t%s\n%s", k.ID, k.Project, k.State, k.Text)
	return nil
}

func (c *cli) snapSend(ctx context.Context, path string, req snap.SnapSend, asJSON bool) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	d.http.Timeout = 0 // the uploads and the start of a session can take minutes
	var res snap.SnapSendResult
	if err := d.call(ctx, http.MethodPost, path+"/send", req, &res); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(res)
	}
	fmt.Fprintln(c.out, res.Summary)
	return nil
}

func (c *cli) snapAdd(ctx context.Context, path string, q url.Values, asJSON bool) error {
	in := c.in
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return &exitError{2, err}
		}
		defer f.Close()
		in = f
	}
	// A little over the limit of the daemon, which refuses a picture that is too large.
	raw, err := io.ReadAll(io.LimitReader(in, 21<<20))
	if err != nil {
		return &exitError{2, err}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	data, err := d.raw(ctx, http.MethodPost, "/v1/snaps/shots?"+q.Encode(), http.DetectContentType(raw), raw)
	if err != nil {
		return err
	}
	var added snap.SnapAdded
	if err := json.Unmarshal(data, &added); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(added)
	}
	fmt.Fprintf(c.out, "Added screenshot %s to basket %s.\n", added.Shot, added.Basket)
	return nil
}

func (c *cli) snapExport(ctx context.Context, basket, dir string) error {
	var k snap.SnapBasket
	if err := c.daemonCall(ctx, http.MethodGet, basket, nil, &k); err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for i, s := range k.Shots {
		data, err := d.raw(ctx, http.MethodGet, basket+"/shots/"+url.PathEscape(s.ID)+"/image?rendered=1", "", nil)
		if err != nil {
			return err
		}
		out := filepath.Join(dir, fmt.Sprintf("snap-%d.png", i+1))
		if err := os.WriteFile(out, data, 0o600); err != nil {
			return err
		}
		fmt.Fprintln(c.out, out)
	}
	return nil
}

func (c *cli) snapSet(ctx context.Context, basket, file string) error {
	text, err := c.readBody(file)
	if err != nil {
		return err
	}
	var in snap.SnapSet
	if err := app.Decode([]byte(text), &in); err != nil {
		return &exitError{2, err}
	}
	var k snap.SnapBasket
	if err := c.daemonCall(ctx, http.MethodPut, basket, in, &k); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Saved %s at revision %d.\n", k.ID, k.Revision)
	return nil
}

func (c *cli) printSnaps(list snap.SnapList) {
	if len(list.Baskets) == 0 {
		fmt.Fprintln(c.out, "No basket. Add a screenshot with: oversire snap add FILE")
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPROJECT\tSTATE\tSHOTS\tITEM")
	for _, k := range list.Baskets {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", k.ID, k.Project, k.State, len(k.Shots), k.Key)
	}
	tw.Flush()
}
