package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
)

// Actions gives the cloud entries of the table of actions.
func (a *Account) Actions() []action.Spec {
	atHome := func(run func(context.Context, action.Call) (action.Answer, error)) func(context.Context, action.Call) (action.Answer, error) {
		return func(ctx context.Context, c action.Call) (action.Answer, error) {
			_, home := a.o.Home()
			if err := c.AtHome(home); err != nil {
				return action.Answer{}, err
			}
			return run(ctx, c)
		}
	}
	return []action.Spec{
		{ID: "cloud.login", Title: "Connect this Mac to the cloud", Kind: action.Settings, Command: "cloud login",
			Help:      "Connects the home machine to OverSire Cloud with a pairing code from the console, or with a device token. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: atHome(a.login),
			Args: []action.Arg{
				{Name: "url", Type: action.String, Help: "The URL of the cloud. Default: the URL that the home machine holds."},
				{Name: "credential", Type: action.String, Required: true, Secret: true, Help: "The pairing code or the device token."},
			}},
		{ID: "cloud.logout", Title: "Disconnect this Mac from the cloud", Kind: action.Settings, Command: "cloud logout",
			Help:      "Deletes the device token of the home machine, which then polls. The webhooks and the other machines stay. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: atHome(a.logout)},
		{ID: "cloud.setEnabled", Title: "Turn the live updates on or off", Kind: action.Settings, Command: "cloud on",
			Help:      "Turns the live updates from OverSire Cloud on or off. Off: the home machine polls. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: atHome(a.setEnabled),
			Args: []action.Arg{{Name: "on", Type: action.Bool, Required: true, Help: "On or off."}}},
		{ID: "cloud.status", Title: "Cloud status", Kind: action.Read, Command: "cloud status",
			Help: "Reads the OverSire Cloud state that the home machine holds: on or off, the connection, and the hub health and devices. It does not call the cloud.",
			Run:  a.status},
		{ID: "cloud.runnerCode", Title: "Make a runner code", Kind: action.Change, Command: "hub pair --account",
			Help:      "Makes a pairing code for a runner of this account. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: atHome(a.runnerCode)},
		{ID: "cloud.answer", Title: "Answer a runner in the cloud", Kind: action.Change, AppOnly: "use oversire question answer",
			Help: "Answers a question or a permission prompt of a runner session that only the cloud reaches.", Run: a.answer,
			Args: []action.Arg{
				{Name: "session", Type: action.String, Required: true, Help: "The id of the runner session."},
				{Name: "permission", Type: action.String, Help: "The id of the permission prompt."},
				{Name: "allow", Type: action.Bool, Help: "Allow or deny the permission."},
				{Name: "answer", Type: action.Object, Help: "The answer of a question."},
			}},
	}
}

func (a *Account) login(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ URL, Credential string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	old := a.current()
	res, err := a.Login(ctx, in.URL, in.Credential, c.Who)
	if err != nil {
		return action.Answer{}, err
	}
	summary := fmt.Sprintf("Connected to the cloud at %s as device %s (%s).", res.URL, res.Device, res.Role)
	// The health of another account is not read yet, so the account has no webhook.
	if otherCloud(old, a.current()) {
		if _, text := a.hooks.missing(nil); text != "" {
			summary += " " + text
		}
	}
	return action.Answer{Summary: summary, Data: res}, nil
}

func (a *Account) logout(ctx context.Context, c action.Call) (action.Answer, error) {
	if err := a.Logout(ctx, c.Who); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "Disconnected from the cloud. This Mac polls."}, nil
}

func (a *Account) setEnabled(_ context.Context, c action.Call) (action.Answer, error) {
	var in struct{ On *bool }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.On == nil {
		return action.Answer{}, action.NotAllowed("Give on: true or false.")
	}
	changed, err := a.SetEnabled(*in.On, c.Who)
	if err != nil {
		return action.Answer{}, err
	}
	state := "off"
	if *in.On {
		state = "on"
	}
	summary := "Live updates are " + state + "."
	if !changed {
		summary = "Live updates were " + state + " already."
	}
	return action.Answer{Summary: summary, Data: map[string]bool{"enabled": *in.On}}, nil
}

// cloudStatus is the data of cloud.status. The app of earlier versions gave the same fields.
type cloudStatus struct {
	Enabled     bool       `json:"enabled"`
	Connected   bool       `json:"connected"`
	State       string     `json:"state"`
	Error       string     `json:"error,omitempty"`
	URL         string     `json:"url,omitempty"`
	LastEventAt *time.Time `json:"lastEventAt,omitempty"`
	LastPoll    *time.Time `json:"lastPoll,omitempty"`
	Hub         *statusHub `json:"hub,omitempty"`
	Device      string     `json:"device,omitempty"`
	SignedIn    bool       `json:"signedIn"`
	Sync        any        `json:"sync,omitempty"`
	// MissingHooks counts the repos and workspaces with no webhook. MissingText says what to do.
	MissingHooks int    `json:"missingHooks,omitempty"`
	MissingText  string `json:"missingText,omitempty"`
}

type statusHub struct {
	Version          *string        `json:"version"`
	Events           int            `json:"events"`
	RetentionHours   int            `json:"retentionHours"`
	RowsWrittenToday int            `json:"rowsWrittenToday"`
	LastWebhookAt    *time.Time     `json:"lastWebhookAt"`
	Devices          []statusDevice `json:"devices"`
}

type statusDevice struct {
	Name      string     `json:"name"`
	Connected bool       `json:"connected"`
	Lag       int        `json:"lag"`
	LastSeen  *time.Time `json:"lastSeen"`
}

// hubStatus reads the answer of GET /v1/health. It gives nil when there is none.
func hubStatus(health json.RawMessage) *statusHub {
	var h struct {
		Version                                  *string
		Events, RetentionHours, RowsWrittenToday int
		LastWebhookAt                            *int64 // in ms, as lastSeen
		Devices                                  []struct {
			ID, Name  string
			Connected bool
			Lag       int
			LastSeen  *int64
		}
	}
	if len(health) == 0 || json.Unmarshal(health, &h) != nil {
		return nil
	}
	at := func(ms *int64) *time.Time {
		if ms == nil {
			return nil
		}
		t := time.UnixMilli(*ms).UTC().Truncate(time.Second)
		return &t
	}
	out := &statusHub{Version: h.Version, Events: h.Events, RetentionHours: h.RetentionHours, RowsWrittenToday: h.RowsWrittenToday,
		LastWebhookAt: at(h.LastWebhookAt), Devices: []statusDevice{}}
	for _, d := range h.Devices {
		name := d.Name
		if name == "" {
			name = d.ID
		}
		out.Devices = append(out.Devices, statusDevice{Name: name, Connected: d.Connected, Lag: d.Lag, LastSeen: at(d.LastSeen)})
	}
	return out
}

func (a *Account) status(context.Context, action.Call) (action.Answer, error) {
	f := a.current()
	out := cloudStatus{Enabled: f.On, Connected: f.On && f.Device != "", State: "off", URL: f.Hub, Device: f.Device, SignedIn: f.Device != ""}
	live := a.o.Status()
	if !live.LastPoll.IsZero() {
		at := live.LastPoll.UTC().Truncate(time.Second)
		out.LastPoll = &at
	}
	if out.Connected {
		out.State, out.Error, out.Hub = live.State, live.Error, hubStatus(live.Health)
		if !live.LastEvent.IsZero() {
			at := live.LastEvent.UTC().Truncate(time.Second)
			out.LastEventAt = &at
		}
		if len(live.Health) > 0 {
			out.MissingHooks, out.MissingText = a.hooks.missing(live.Health)
		}
	}
	summary := "OverSire Cloud is off."
	if out.Enabled {
		summary = "OverSire Cloud: " + out.State + "."
	}
	// With live updates off, the line above tells it all.
	if live.Sync != nil && (f.On || f.Device == "") {
		out.Sync = live.Sync
		summary += " " + live.SyncText
	}
	return action.Answer{Summary: summary, Data: out}, nil
}

func (a *Account) runnerCode(ctx context.Context, _ action.Call) (action.Answer, error) {
	api, err := a.API(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	code, err := api.PairingCode(ctx, wire.DeviceRoleRunner)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "Made a runner code.", Data: map[string]string{"code": code, "hub": api.Hub}}, nil
}

func (a *Account) answer(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Session, Permission string
		Allow               *bool
		Answer              json.RawMessage
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	var path string
	var body any
	switch {
	case in.Session == "":
		return action.Answer{}, action.NotAllowed("Give the session.")
	case in.Permission != "" && in.Allow != nil:
		path, body = "/permission", map[string]any{"permission": in.Permission, "allow": *in.Allow}
	case len(in.Answer) > 0:
		path, body = "/answer", in.Answer
	default:
		return action.Answer{}, action.NotAllowed("Give a permission with allow, or an answer.")
	}
	api, err := a.API(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	err = api.Do(ctx, http.MethodPost, "/v1/runner-sessions/"+url.PathEscape(in.Session)+path, body, nil)
	result, summary := "sent", "The answer is sent."
	if e, ok := errors.AsType[*StatusError](err); ok {
		switch e.Code {
		case http.StatusConflict:
			result, summary, err = "alreadyAnswered", "The question has an answer already.", nil
		case http.StatusNotFound, http.StatusGone:
			result, summary, err = "gone", "The question is gone.", nil
		}
	}
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: summary, Data: map[string]string{"result": result}}, nil
}
