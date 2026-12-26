package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	webserver "github.com/oversire/cli/internal/server"
)

func TestHelp(t *testing.T) {
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	run := func(context.Context, webserver.Call) (webserver.Answer, error) { return webserver.Answer{}, nil }
	for _, s := range []webserver.Action{{ID: "item.setStatus", Command: "item status"}, {ID: "item.get", Command: "item show"},
		{ID: "mirror.read", AppOnly: "member only"}} {
		s.Title, s.Help, s.Kind, s.Run = s.ID, "Help of "+s.ID+".", webserver.ActionChange, run
		book.Add(s)
	}
	const (
		status = "\nitem.setStatus  change  oversire item status\n  Help of item.setStatus.\n"
		get    = "\nitem.get  change  oversire item show\n  Help of item.get.\n"
		start  = "Start the OverSire daemon to see the arguments.\n"
	)
	itemFamily, _ := familyNamed("item")
	paceFamily, _ := familyNamed("pace")
	item, pace := itemFamily.usage, paceFamily.usage
	for _, tc := range []struct {
		name string
		args []string
		down bool // no daemon
		out  string
		ids  string // the ids of the JSON page
		code int
	}{
		{name: "no word", args: []string{"help"}, out: usageText()},
		{name: "family", args: []string{"help", "item"}, out: item + get + status},
		{name: "two words", args: []string{"help", "item", "status"}, out: item + status},
		{name: "two words with no operation", args: []string{"help", "item", "nothing"}, out: item + get + status},
		{name: "family with no entry", args: []string{"--help", "pace"}, out: pace},
		{name: "family with no usage lines", args: []string{"help", "status"}, out: usageText()},
		{name: "json", args: []string{"help", "item", "status", "--json"}, ids: "item.setStatus"},
		{name: "json of all", args: []string{"help", "--json"}, ids: "item.get item.setStatus mirror.read"},
		{name: "unknown word", args: []string{"help", "nothing"}, code: 2},
		{name: "unknown flag", args: []string{"help", "--nope"}, code: 2},
		{name: "no daemon", args: []string{"help", "item"}, down: true, out: item + start},
		{name: "no daemon, json", args: []string{"help", "item", "--json"}, down: true, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			if tc.down {
				ln, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				port := ln.Addr().(*net.TCPAddr).Port
				ln.Close()
				if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port}}); err != nil {
					t.Fatal(err)
				}
			} else {
				appDaemon(t, c, book.Routes()...)
			}
			err := c.dispatch(context.Background(), tc.args)
			code := 0
			if e, ok := errors.AsType[*exitError](err); ok {
				code = e.code
			} else if err != nil {
				code = 1
			}
			if code != tc.code {
				t.Fatalf("code %d: %v", code, err)
			}
			if tc.ids != "" {
				var page app.ActionsPage
				if err := json.Unmarshal(out.Bytes(), &page); err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, a := range page.Actions {
					ids = append(ids, a.ID)
				}
				if got := strings.Join(ids, " "); got != tc.ids {
					t.Errorf("ids %q", got)
				}
			} else if out.String() != tc.out {
				t.Errorf("got\n%s", out)
			}
		})
	}
}
