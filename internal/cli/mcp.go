package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

const mcpHelp = `  oversire mcp key add NAME [--json]                   make an access key for one machine or client; it shows one time
  oversire mcp key ls [--json]                         list the keys and their last use
  oversire mcp key rm NAME                             remove a key; it stops at once
`

func mcpUsage() error { return &ExitError{2, errors.New("usage:\n" + mcpHelp)} }

func (c *CLI) mcp(ctx context.Context, args []string) error {
	if len(args) < 2 || args[0] != "key" {
		return mcpUsage()
	}
	pos, asJSON, err := c.runtimeFlags("mcp key "+args[1], mcpHelp, args[2:], nil)
	if err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	switch {
	case args[1] == "add" && len(pos) == 1:
		return c.mcpKeyAdd(ctx, d, pos[0], asJSON)
	case args[1] == "ls" && len(pos) == 0:
		return c.mcpKeyList(ctx, d, asJSON)
	case args[1] == "rm" && len(pos) == 1:
		if err := d.call(ctx, http.MethodDelete, "/v1/mcp-keys/"+url.PathEscape(pos[0]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The key %s is removed.\n", pos[0])
		return nil
	}
	return mcpUsage()
}

func (c *CLI) mcpKeyAdd(ctx context.Context, d DaemonClient, name string, asJSON bool) error {
	var made fleet.MCPKeyMade
	if err := d.call(ctx, http.MethodPost, "/v1/mcp-keys", fleet.MCPKeyNew{Name: name}, &made); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(made)
	}
	fmt.Fprintf(c.out, "%s\nThis is the key %s. It shows one time. The client sends it as the header \"Authorization: Bearer KEY\".\n",
		made.Key, made.Name)
	return nil
}

func (c *CLI) mcpKeyList(ctx context.Context, d DaemonClient, asJSON bool) error {
	var server fleet.MCPServer
	if err := d.call(ctx, http.MethodGet, "/v1/mcp-keys", nil, &server); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(server)
	}
	if server.URL != "" {
		fmt.Fprintln(c.out, "Address for other machines: "+server.URL)
	}
	fmt.Fprintln(c.out, "Address on this machine: "+server.LocalURL)
	if len(server.Keys) == 0 {
		fmt.Fprintln(c.out, "No access key. Make one: oversire mcp key add NAME")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMADE\tLAST USE")
	for _, k := range server.Keys {
		last := "never"
		if k.LastUsed != nil {
			last = k.LastUsed.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", k.Name, k.MadeAt.Local().Format(time.DateOnly), last)
	}
	return tw.Flush()
}
