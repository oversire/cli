package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

const mcpHelp = `  oversire mcp                                         serve the MCP tools of the home on stdin and stdout (Claude Desktop)
  oversire mcp key add NAME [--json]                   make an access key for one machine or client; it shows one time
  oversire mcp key ls [--json]                         list the keys and their last use
  oversire mcp key rm NAME                             remove a key; it stops at once
`

func mcpUsage() error { return &ExitError{2, errors.New("usage:\n" + mcpHelp)} }

func (c *CLI) mcp(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return c.mcpServe(ctx)
	}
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

// mcpServe connects an MCP client on stdin and stdout to the MCP server: one JSON-RPC message for each line. It ends
// at the end of stdin, after the open calls. A cancel of ctx ends it at once.
func (c *CLI) mcpServe(ctx context.Context) error {
	lines := make(chan []byte)
	var readErr error // set before lines closes
	go func() {
		defer close(lines)
		r := bufio.NewReader(c.in)
		for {
			line, err := r.ReadBytes('\n')
			if line = bytes.TrimSpace(line); len(line) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr = err
				}
				return
			}
		}
	}()
	b := &mcpBridge{c: c}
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if ok {
				b.take(ctx, line)
				continue
			}
			done := make(chan struct{})
			go func() {
				b.calls.Wait()
				close(done)
			}()
			select {
			case <-ctx.Done():
				return nil
			case <-done:
				return readErr
			}
		}
	}
}

// mcpBridge is one run of `oversire mcp`. Only the read loop uses session. mu guards stdout.
type mcpBridge struct {
	c       *CLI
	session string // the Mcp-Session-Id of initialize
	calls   sync.WaitGroup
	mu      sync.Mutex
}

// mcpMessage is one line of the client. A request has an id and a method.
type mcpMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	raw    []byte
}

// take sends one line to the server. initialize ends before the next line, because it gives the session.
func (b *mcpBridge) take(ctx context.Context, line []byte) {
	if !json.Valid(line) {
		b.reject(json.RawMessage("null"), -32700, "The line is not JSON.")
		return
	}
	m := mcpMessage{raw: line}
	_ = json.Unmarshal(line, &m) // a value that is not an object has no id
	if m.Method == "" {
		m.ID = nil // a response of the client
	}
	// Each message gets a new client, so a new credential or pairing needs no restart. It is made here, in one
	// goroutine, because it can write the files of the pair.
	d, err := b.c.agentClient()
	if err != nil {
		b.fail(m, err)
		return
	}
	if m.Method == "initialize" {
		b.session = b.send(ctx, d, b.session, m)
		return
	}
	session := b.session
	b.calls.Go(func() { b.send(ctx, d, session, m) })
}

// send does one call and writes its answer. It gives the session for the next call.
func (b *mcpBridge) send(ctx context.Context, d DaemonClient, session string, m mcpMessage) string {
	answer, next, err := d.rpc(ctx, session, m.raw)
	var line bytes.Buffer
	if err == nil && len(answer) > 0 && json.Compact(&line, answer) != nil {
		err = errors.New("The answer of the MCP server is not JSON.")
	}
	switch {
	case ctx.Err() != nil:
	case err != nil:
		b.fail(m, err)
	case line.Len() > 0:
		b.write(line.Bytes())
	}
	if next == "" {
		return session
	}
	return next
}

// fail tells a failed message: a request gets a JSON-RPC error, all others a line on stderr.
func (b *mcpBridge) fail(m mcpMessage, err error) {
	if m.ID != nil {
		b.reject(m.ID, -32000, err.Error())
		return
	}
	fmt.Fprintln(b.c.stderr(), "oversire mcp: "+err.Error())
}

func (b *mcpBridge) reject(id json.RawMessage, code int, msg string) {
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
	b.write(line)
}

func (b *mcpBridge) write(line []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = b.c.out.Write(append(line, '\n'))
}

// rpc posts one JSON-RPC message to the MCP server. The answer is empty when the server has none. next is the
// session id that the answer gives.
func (d DaemonClient) rpc(ctx context.Context, session string, message []byte) (answer []byte, next string, err error) {
	d.mcpSession = session
	d.http = &http.Client{Timeout: actionTimeout}
	resp, err := d.do(ctx, http.MethodPost, "/v1/mcp", message)
	if err != nil {
		return nil, "", d.noAnswer()
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, app.MaxCallBody))
	switch {
	case resp.StatusCode/100 != 2:
		return nil, "", d.statusError(resp, data)
	case err != nil:
		return nil, "", d.noAnswer()
	case resp.StatusCode == http.StatusAccepted:
		return nil, "", nil
	}
	typ := resp.Header.Get("Content-Type")
	if got, _, _ := mime.ParseMediaType(typ); got != "application/json" {
		return nil, "", fmt.Errorf("The MCP server answered with the type %q. oversire mcp reads only JSON.", typ)
	}
	return data, resp.Header.Get(mcpSessionHeader), nil
}
