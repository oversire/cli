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
	"strings"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
)

const itemPageUsage = `usage:
  oversire item draft [--title T] [--body-file F|-] [--tidy] [--key KEY] [--project P] [--json]
  oversire item image <KEY> ID --out FILE [--json]
  oversire item image --intake INTAKE ID --project P --out FILE [--json]`

// itemDraft runs `oversire item draft`: AI text for a new item. It writes nothing to the tracker.
func (c *cli) itemDraft(ctx context.Context, args []string) error {
	f := c.newAppFlags("item draft")
	title := f.fs.String("title", "", "the title or the note")
	bodyFile := f.fs.String("body-file", "", "the Markdown description: a file, or - for stdin")
	key := f.fs.String("key", "", "the key of the item that the text is of")
	tidy := f.fs.Bool("tidy", false, "rewrite the description")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 0 || *title == "" && *bodyFile == "" {
		return f.usage(itemPageUsage, err)
	}
	a := map[string]any{"mode": "draft"}
	if *tidy {
		a["mode"] = "tidy"
	}
	for name, v := range map[string]string{"title": *title, "key": strings.ToUpper(*key), "project": strings.ToUpper(*f.project)} {
		if v != "" {
			a[name] = v
		}
	}
	if *bodyFile != "" {
		body, err := c.readBody(*bodyFile)
		if err != nil {
			return err
		}
		a["body"] = body
	}
	return c.runAction(ctx, f, "item.draft", a, c.printDraft)
}

func (c *cli) printDraft(data json.RawMessage) error {
	var d work.ItemDraft
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	for _, t := range d.Alternatives {
		fmt.Fprintf(c.out, "other title  %s\n", t)
	}
	for name, value := range d.Fields {
		fmt.Fprintf(c.out, "%s  %s\n", name, value)
	}
	if d.Project != "" {
		fmt.Fprintf(c.out, "project  %s  %s\n", d.Project, d.Reason)
	}
	if d.Body != "" {
		fmt.Fprintln(c.out, d.Body)
	}
	return nil
}

// itemImage runs `oversire item image`: it saves a picture of an item or of an intake item.
func (c *cli) itemImage(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("item image", flag.ContinueOnError)
	out := fs.String("out", "", "the file to write")
	intake := fs.String("intake", "", "the id of an intake item")
	project := fs.String("project", "", "the project of the intake item, or of a bare item number")
	asJSON := fs.Bool("json", false, "print JSON")
	words, err := parseMixed(fs, args, itemPageUsage)
	if err != nil {
		return err
	}
	want := 2
	if *intake != "" {
		want = 1
	}
	if len(words) != want || *out == "" || *intake != "" && *project == "" {
		return &exitError{2, errors.New(itemPageUsage)}
	}
	q := url.Values{}
	if *intake != "" {
		q.Set("intake", *intake)
		q.Set("project", *project)
	} else {
		key, err := itemKey(words[0], *project)
		if err != nil {
			return &exitError{2, err}
		}
		q.Set("key", key)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	res, err := d.do(ctx, http.MethodGet, "/v1/item-images/"+url.PathEscape(words[want-1])+"?"+q.Encode(), nil)
	if err != nil {
		return &exitError{3, session.ErrNoDaemon}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 21<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return d.statusError(res, data)
	}
	if err := os.WriteFile(*out, data, 0o600); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(map[string]any{"file": *out, "bytes": len(data), "type": res.Header.Get("Content-Type")})
	}
	fmt.Fprintf(c.out, "Wrote %s (%d bytes).\n", *out, len(data))
	return nil
}
