package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

const maxPaceBody = 16 << 10

// paceRoutes serves the pace settings and page. They run on home.
type paceRoutes struct {
	book   *pace.Book
	store  *pace.Store
	group  agentaccount.Group
	events pace.Events
	clock  func() time.Time
}

// PaceRoutes gives the /v1/pace routes of the page and the settings. It gives the book the group: on a member the
// book does nothing. A member forwards the routes with fwd. With no fwd, it answers 409 with the home name.
func PaceRoutes(b *pace.Book, store *pace.Store, g agentaccount.Group, events pace.Events, clock func() time.Time, fwd *Forward) []Route {
	b.SetGroup(g)
	r := paceRoutes{book: b, store: store, group: g, events: events, clock: clock}
	home := accountRoutes{group: g}.home
	if fwd != nil {
		home = fwd.Wrap
	}
	return []Route{
		{Pattern: "GET /v1/pace", Access: Member, Handle: home(r.get)},
		{Pattern: "PUT /v1/pace/settings", Access: Member,
			Handle: RefuseDaemonUnlessForwarded("only an app or the CLI changes the pace settings", home(r.put))},
	}
}

// get answers the page. ?account=ID keeps one account.
func (r paceRoutes) get(w http.ResponseWriter, req *http.Request) {
	account := req.URL.Query().Get("account")
	if account != "" && !agentaccount.AccountIDRE.MatchString(account) {
		WriteError(w, http.StatusBadRequest, "The account id "+account+" is not valid.")
		return
	}
	WriteJSON(w, http.StatusOK, r.book.Page(account))
}

func (r paceRoutes) put(w http.ResponseWriter, req *http.Request) {
	var next pace.PaceSettings
	if !Decode(w, req, maxPaceBody, "bad json: ", &next) {
		return
	}
	by := "app"
	if req.URL.Query().Get("by") == "cli" {
		by = "cli"
	}
	from := r.from(req)
	old := r.store.Get()
	out, err := r.store.Put(next, by+"@"+from)
	var stale *pace.StaleError
	switch {
	case errors.As(err, &stale):
		WriteJSON(w, http.StatusConflict, map[string]any{"error": pace.ErrStale.Error(), "current": stale.Current})
	case errors.Is(err, pace.ErrInvalid):
		WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), pace.ErrInvalid.Error()+": "))
	case err != nil:
		Fail(w, err)
	default:
		r.changed(req.Context(), old, out, by, from)
		WriteJSON(w, http.StatusOK, out)
	}
}

// from gives the machine of the caller.
func (r paceRoutes) from(req *http.Request) string {
	c, _ := CallerFrom(req.Context())
	if c.Loopback {
		return r.book.Machine()
	}
	return cmp.Or(c.Machine, c.Name, r.book.Machine())
}

// changed writes the settings.changed row when a top-level key changed. from is the machine of the caller.
func (r paceRoutes) changed(ctx context.Context, old, now pace.PaceSettings, by, from string) {
	if r.events == nil {
		return
	}
	var keys []string
	for _, k := range []struct {
		name    string
		changed bool
	}{
		{"on", old.On != now.On}, {"reserve", old.Reserve != now.Reserve}, {"margin", old.Margin != now.Margin},
		{"atReserve", old.AtReserve != now.AtReserve}, {"wake", old.Wake != now.Wake}, {"applies", old.Applies != now.Applies},
		{"accounts", !reflect.DeepEqual(old.Accounts, now.Accounts)},
	} {
		if k.changed {
			keys = append(keys, k.name)
		}
	}
	if len(keys) == 0 {
		return
	}
	payload, _ := json.Marshal(map[string]any{"section": "pace", "keys": keys, "from": from}) // strings only: no error
	r.events.AddFor(ctx, session.DaemonSession{}, event.Draft{
		ID: fmt.Sprintf("pace:%s:settings:%d", r.book.Machine(), now.Revision), At: r.clock(), Kind: settings.KindSettingsChanged,
		ActorType: event.ActorHuman, Via: by, Summary: "Pacing settings changed from " + from, Payload: payload,
	})
}

// PaceGateRoutes gives the route of the pace gate. The CLI on this machine calls it.
func PaceGateRoutes(k *pace.Keeper) []Route {
	gate := func(w http.ResponseWriter, req *http.Request) {
		var r pace.PaceGateRequest
		if !Decode(w, req, maxPaceBody, "bad json: ", &r) {
			return
		}
		a, err := k.Gate(r)
		if err != nil {
			Fail(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, a)
	}
	return []Route{{Pattern: "POST /v1/pace/gate", Access: LoopbackOnly, Handle: gate}}
}

// PaceWaitRoutes gives the route of the pace wait. The CLI on this machine calls it.
func PaceWaitRoutes(wk *pace.Waker) []Route {
	wait := func(w http.ResponseWriter, req *http.Request) {
		max := pace.MaxWait
		if raw := req.URL.Query().Get("max"); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil {
				WriteError(w, http.StatusBadRequest, "The max is not a duration.")
				return
			}
			max = d
		}
		out, err := wk.Wait(req.Context(), req.URL.Query().Get("session"), max)
		if err != nil {
			Fail(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, out)
	}
	return []Route{{Pattern: "GET /v1/pace/wait", Access: LoopbackOnly, Handle: wait}}
}

// PaceHomeReader gives the call that asks home for the pace of one account: GET /v1/pace?account=ID with the token
// of the group. A nil client gets a client with a 10 s limit.
func PaceHomeReader(client *http.Client) pace.ReadHome {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return func(ctx context.Context, base, token, account string) (pace.PacePage, error) {
		var page pace.PacePage
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/pace?account="+url.QueryEscape(account), nil)
		if err != nil {
			return page, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(ForwardedHeader, "1")
		resp, err := client.Do(req)
		if err != nil {
			return page, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxPaceBody)) // a cut body does not decode
		if resp.StatusCode != http.StatusOK {
			return page, fmt.Errorf("home answered %s to GET /v1/pace", resp.Status)
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return page, fmt.Errorf("the pace of home is not valid: %w", err)
		}
		return page, nil
	}
}
