// The access keys of the MCP server of the home (OVERSIRE-1500). A key opens only POST /v1/mcp.

package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

const (
	mcpKeyPrefix = "ovs_mcp_"      // not a session token (osw1.) and not a group credential (osd1.)
	mcpUseEvery  = 5 * time.Minute // the smallest time between two writes of the file for the last use
	mcpKeyKind   = fleet.DeviceKind("mcp")
)

var (
	mcpKeyName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)
	keyID      = regexp.MustCompile(`^[A-Za-z0-9_-]*$`)
	keyRepo    = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?$`)
)

// MCPKeyRoster is the group as the access keys use it (fleet.Roster).
type MCPKeyRoster interface {
	Snapshot() (fleet.Group, bool)
	Self() fleet.GroupMember
}

type mcpKey struct {
	ID       string     `json:"id"` // of the rows of the key, so a name that comes again has its own rows
	Name     string     `json:"name"`
	Hash     string     `json:"sha256"`
	MadeAt   time.Time  `json:"madeAt"`
	LastUsed *time.Time `json:"lastUsed,omitempty"`
}

// mcpKeyFile is the content of mcp-keys.json. The keys work only in this group, while the home does not move.
type mcpKeyFile struct {
	Group string   `json:"group"`
	Epoch int      `json:"homeEpoch"`
	Keys  []mcpKey `json:"keys"`
}

// MCPKeys keeps the hash of each access key of the home.
type MCPKeys struct {
	path   string
	roster MCPKeyRoster
	rows   fleet.Rows
	log    *slog.Logger
	now    func() time.Time

	mu    sync.Mutex
	file  mcpKeyFile
	saved time.Time // the last write of the file
}

// NewMCPKeys reads the keys of the file path. A file that cannot be read gives no key.
func NewMCPKeys(path string, roster MCPKeyRoster, rows fleet.Rows, log *slog.Logger, now func() time.Time) *MCPKeys {
	k := &MCPKeys{path: path, roster: roster, rows: rows, log: log, now: now}
	var f mcpKeyFile
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &f) == nil {
		k.file = f
	}
	return k
}

// home gives the group, and true when this machine is its home.
func (k *MCPKeys) home() (fleet.Group, bool) {
	g, ok := k.roster.Snapshot()
	return g, ok && g.Home != "" && g.Home == k.roster.Self().Machine
}

// keysLocked gives the keys of g. The keys of another group or of before a move of the home are none.
func (k *MCPKeys) keysLocked(g fleet.Group) []mcpKey {
	if k.file.Group != g.ID || k.file.Epoch != g.HomeEpoch {
		return nil
	}
	return k.file.Keys
}

func (k *MCPKeys) saveLocked(f mcpKeyFile) error {
	if err := config.WriteJSON(k.path, f); err != nil {
		return err
	}
	k.file, k.saved = f, k.now()
	return nil
}

// Verify gives the caller of an access key. A key works only on the home.
func (k *MCPKeys) Verify(token string) (Caller, bool) {
	g, home := k.home()
	if !home || !strings.HasPrefix(token, mcpKeyPrefix) {
		return Caller{}, false
	}
	want := hash(token)
	k.mu.Lock()
	defer k.mu.Unlock()
	keys := k.keysLocked(g)
	i := slices.IndexFunc(keys, func(x mcpKey) bool { return subtle.ConstantTimeCompare([]byte(x.Hash), []byte(want)) == 1 })
	if i < 0 {
		return Caller{}, false
	}
	now := k.now()
	used := now.UTC().Truncate(time.Second)
	keys[i].LastUsed = &used
	if now.Sub(k.saved) >= mcpUseEvery {
		if err := k.saveLocked(k.file); err != nil {
			k.log.Warn("mcp keys: could not keep the last use", "err", err)
		}
	}
	return Caller{Kind: kindMCP, Name: keys[i].Name, Machine: "mcp key " + keys[i].Name}, true
}

// List gives the keys that work now, in the order of their making.
func (k *MCPKeys) List() []fleet.MCPKey {
	g, home := k.home()
	k.mu.Lock()
	defer k.mu.Unlock()
	out := []fleet.MCPKey{}
	if home {
		for _, x := range k.keysLocked(g) {
			out = append(out, fleet.MCPKey{Name: x.Name, MadeAt: x.MadeAt, LastUsed: x.LastUsed})
		}
	}
	return out
}

// keyHome is the refusal of a change of the keys on a machine that is not the home.
func keyHome(g fleet.Group) error {
	if g.Home == "" {
		return &CallError{http.StatusConflict, "This machine is not home."}
	}
	return &CallError{http.StatusConflict, "Run this on " + g.Home + "."}
}

// Add makes the key name. Its value is only in the answer.
func (k *MCPKeys) Add(ctx context.Context, name string, who event.Actor) (fleet.MCPKeyMade, error) {
	var none fleet.MCPKeyMade
	g, home := k.home()
	switch {
	case !mcpKeyName.MatchString(name) || name == "." || name == "..": // the name is a part of an address
		return none, &CallError{http.StatusBadRequest, `Give a name of 1 to 40 letters, digits, ".", "_" or "-".`}
	case !home:
		return none, keyHome(g)
	}
	token := newToken(mcpKeyPrefix)
	made := k.now().UTC().Truncate(time.Second)
	key := mcpKey{ID: "mcp-" + app.RandomHex(8), Name: name, Hash: hash(token), MadeAt: made}
	k.mu.Lock()
	keys := k.keysLocked(g)
	var err error
	if slices.ContainsFunc(keys, func(x mcpKey) bool { return x.Name == name }) {
		err = &CallError{http.StatusConflict, "A key has the name " + name + ". Remove it first, or give another name."}
	} else {
		err = k.saveLocked(mcpKeyFile{Group: g.ID, Epoch: g.HomeEpoch, Keys: append(slices.Clone(keys), key)})
	}
	k.mu.Unlock()
	if err != nil {
		return none, err
	}
	k.row(ctx, key, fleet.KindDevicePaired, "paired", "Paired "+name, nil, who)
	return fleet.MCPKeyMade{Name: name, MadeAt: made, Key: token}, nil
}

// Remove ends the key name at once.
func (k *MCPKeys) Remove(ctx context.Context, name string, who event.Actor) error {
	g, home := k.home()
	if !home {
		return keyHome(g)
	}
	k.mu.Lock()
	keys := k.keysLocked(g)
	i := slices.IndexFunc(keys, func(x mcpKey) bool { return x.Name == name })
	if i < 0 {
		k.mu.Unlock()
		return &CallError{http.StatusNotFound, "No key " + name + "."}
	}
	key := keys[i]
	err := k.saveLocked(mcpKeyFile{Group: g.ID, Epoch: g.HomeEpoch, Keys: slices.Delete(slices.Clone(keys), i, i+1)})
	k.mu.Unlock()
	if err != nil {
		return err
	}
	k.row(ctx, key, fleet.KindDeviceRevoked, "revoked", "Revoked "+name, map[string]string{"by": "remove"}, who)
	return nil
}

func (k *MCPKeys) row(ctx context.Context, key mcpKey, kind, suffix, summary string, more map[string]string, who event.Actor) {
	d := fleet.GroupDevice{DeviceID: key.ID, Name: key.Name, Kind: mcpKeyKind, Machine: "mcp key " + key.Name}
	k.rows.Add(ctx, fleet.DeviceRow(d, kind, suffix, summary, more, who, k.now()))
}

// Clear deletes all keys when this machine is not the home of their group.
func (k *MCPKeys) Clear() error {
	g, home := k.home()
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.file.Keys) == 0 || home && len(k.keysLocked(g)) > 0 {
		return nil
	}
	return k.saveLocked(mcpKeyFile{Keys: []mcpKey{}})
}

// GroupChanged runs Clear after a change of the group. The roster calls it while it holds its lock, so Clear runs
// later.
func (k *MCPKeys) GroupChanged() {
	go func() {
		if err := k.Clear(); err != nil {
			k.log.Error("mcp keys: could not delete the keys", "err", err)
		}
	}()
}

// Routes gives the routes of /v1/mcp-keys. tools counts the MCP tools. srv knows the addresses of the daemon.
func (k *MCPKeys) Routes(tools func() int, srv *Server) []Route {
	person := func(h http.HandlerFunc) http.HandlerFunc {
		return HumanOnly("Only a person changes the access keys.", h)
	}
	answer := func(w http.ResponseWriter, v any, err error) {
		refused, ok := errors.AsType[*CallError](err)
		switch {
		case ok:
			WriteError(w, refused.Status, refused.Text)
		case err != nil:
			WriteError(w, http.StatusInternalServerError, err.Error())
		default:
			WriteJSON(w, http.StatusOK, v)
		}
	}
	return []Route{
		{Pattern: "GET /v1/mcp-keys", Access: Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			out := fleet.MCPServer{Tools: tools(), LocalURL: "http://" + srv.Listen().Loopback + "/v1/mcp", Keys: k.List()}
			if url := srv.TailnetURL(); url != "" {
				if _, home := k.home(); home {
					out.URL = url + "/v1/mcp"
				}
			}
			answer(w, out, nil)
		}},
		{Pattern: "POST /v1/mcp-keys", Access: HostOnly, Handle: person(func(w http.ResponseWriter, r *http.Request) {
			var in fleet.MCPKeyNew
			if !Decode(w, r, webBodyLimit, "mcp key: ", &in) {
				return
			}
			made, err := k.Add(r.Context(), in.Name, WhoCalls(r, k.roster.Self().Machine))
			w.Header().Set("Cache-Control", "no-store")
			answer(w, made, err)
		})},
		{Pattern: "DELETE /v1/mcp-keys/{name}", Access: HostOnly, Handle: person(func(w http.ResponseWriter, r *http.Request) {
			err := k.Remove(r.Context(), r.PathValue("name"), WhoCalls(r, k.roster.Self().Machine))
			answer(w, map[string]bool{"ok": true}, err)
		})},
	}
}

// keyMay tells that an access key can run s: each read, and each change of keyActions. A new action is not one of
// them until a row of keyActions names it.
func keyMay(s Action) bool {
	switch {
	case s.HumanOnly || s.HostOnly || s.AppOnly != "" || s.Kind == ActionSettings:
		return false
	case s.Kind == ActionRead:
		return !slices.Contains(keyNoReads, s.ID)
	}
	return slices.Contains(keyActions, s.ID)
}

// keyInput checks the args of the call of s by an access key and gives them again as JSON. The round trip leaves one
// value for each name, so the method reads what the check read.
func (m *mcp) keyInput(s Action, input json.RawMessage) (json.RawMessage, error) {
	var args map[string]any
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil {
		return nil, err
	}
	if err := m.keyArgs(s, args); err != nil {
		return nil, err
	}
	return json.Marshal(args)
}

// keyArgs refuses an arg that a key cannot give, also in each call of item.batch.
func (m *mcp) keyArgs(s Action, args map[string]any) error {
	for name, v := range args {
		if err := keyArg(s.ID, name, fmt.Sprint(v)); err != nil {
			return err
		}
	}
	if s.ID != "item.batch" {
		return nil
	}
	calls, _ := args["calls"].([]any)
	for i, c := range calls {
		call, _ := c.(map[string]any)
		id, _ := call["action"].(string)
		if err := m.keyCall(id, call["args"]); err != nil {
			return fmt.Errorf("Call %d (%s): %w", i+1, id, err) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// keyCall checks one call of item.batch.
func (m *mcp) keyCall(id string, args any) error {
	of, ok := m.book.specs[id]
	if !ok || !keyMay(of) {
		return errors.New(keyRefusal) //nolint:staticcheck // a person reads the text
	}
	sub, _ := args.(map[string]any)
	raw, err := json.Marshal(sub)
	if err != nil {
		return err
	}
	if err := app.CheckArgs(of.Args, raw); err != nil {
		return err
	}
	return m.keyArgs(of, sub)
}

// keyArg checks one arg of the action id. An id and a repo go into an address of the code host, so they must not leave
// their part of it.
func keyArg(id, name, value string) error {
	switch {
	case slices.Contains(keyRefusedArgs[id], name):
		return fmt.Errorf("A key cannot give the arg %s of %s.", name, id) //nolint:staticcheck // a person reads the text
	case (name == "run" || name == "runId" || name == "job" || name == "jobId") && !keyID.MatchString(value),
		name == "repo" && (!keyRepo.MatchString(value) || strings.HasPrefix(value, ".") || strings.Contains(value, "/.")):
		return fmt.Errorf("%q is not a valid %s.", value, name) //nolint:staticcheck // a person reads the text
	}
	return nil
}
