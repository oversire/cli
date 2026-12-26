package server

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/vendors"
)

// CloudRoutes gives the hand-over of a sign-in.
func CloudRoutes(c *vendors.Cloud) []Route {
	return []Route{{Pattern: "PUT /v1/cloud/account", Access: HostOnly,
		Handle: HumanOnly("Only a person gives a sign-in. Run oversire cloud login.", takeSignIn(c))}}
}

func takeSignIn(c *vendors.Cloud) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		var in vendors.CloudHandover
		// Not the cause: its text can hold a part of the body.
		if err != nil || app.Decode(body, &in) != nil {
			WriteError(w, http.StatusBadRequest, "The sign-in is not valid.")
			return
		}
		ans, err := c.Take(r.Context(), in)
		if err != nil {
			Fail(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, ans)
	}
}

type cloudActions struct {
	cloud *vendors.Cloud
	hooks *vendors.Hooks
}

// CloudActions gives the sign-in entries of the action table.
func CloudActions(c *vendors.Cloud) []Action {
	a := cloudActions{cloud: c}
	return []Action{
		{ID: "cloud.login", Title: "Connect this Mac to the cloud", Kind: ActionSettings, Command: "cloud login",
			Help:      "Connects the home machine to OverSire Cloud with a pairing code from the console, or with a device token. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: a.login,
			Args: []ActionArg{
				{Name: "url", Type: ArgString, Help: "The URL of the cloud. Default: the URL that the home machine holds."},
				{Name: "credential", Type: ArgString, Required: true, Secret: true, Help: "The pairing code or the device token."},
			}},
		{ID: "cloud.logout", Title: "Disconnect this Mac from the cloud", Kind: ActionSettings, Command: "cloud logout",
			Help:      "Deletes the device token of the home machine, which then polls. The webhooks and the other machines stay. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: a.logout},
		{ID: "cloud.setEnabled", Title: "Turn the live updates on or off", Kind: ActionSettings, Command: "cloud on",
			Help:      "Turns the live updates from OverSire Cloud on or off. Off: the home machine polls. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: a.setEnabled,
			Args: []ActionArg{{Name: "on", Type: ArgBool, Required: true, Help: "On or off."}}},
		{ID: "cloud.status", Title: "Cloud status", Kind: ActionRead, Command: "cloud status",
			Help: "Reads the OverSire Cloud state that the home machine holds: on or off, the connection, and the hub health and devices. It does not call the cloud.",
			Run:  a.status},
		{ID: "cloud.runnerCode", Title: "Make a runner code", Kind: ActionChange, Command: "hub pair --account",
			Help:      "Makes a pairing code for a runner of this account. A person runs it.",
			HumanOnly: true, HostOnly: true, Run: a.runnerCode},
	}
}

// HookActions gives the webhook entries of the action table.
func HookActions(c *vendors.Cloud, h *vendors.Hooks) []Action {
	a := cloudActions{cloud: c, hooks: h}
	return []Action{
		{ID: "cloud.hooks", Title: "Webhooks of the cloud", Kind: ActionRead, Command: "cloud hooks",
			Help: "Reads the state of the webhook of each repo and Plane workspace that you follow. It asks GitHub and Plane, and keeps the answer for 60 s.",
			Run:  a.showHooks},
		{ID: "cloud.repairHooks", Title: "Repair the webhooks", Kind: ActionChange, Command: "cloud hooks repair",
			Help:      "Makes or repairs the webhooks. With no target, it repairs each hook that is not live. A person runs it on the home machine.",
			HumanOnly: true, HostOnly: true, Run: a.repairHooks,
			Args: []ActionArg{{Name: "targets", Type: ArgStrings, Help: "Repos as owner/name, or workspaces."}}},
		{ID: "cloud.setRetention", Title: "Set how long the cloud keeps events", Kind: ActionSettings, Command: "cloud retention",
			Help: "Sets the hours that OverSire Cloud keeps the events of the webhooks.",
			Run:  a.setRetention,
			Args: []ActionArg{{Name: "hours", Type: ArgInt, Required: true, Help: "1 to 720."}}},
	}
}

func (a cloudActions) login(ctx context.Context, c Call) (Answer, error) {
	var in struct{ URL, Credential string }
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	res, note, err := a.cloud.Login(ctx, in.URL, in.Credential, c.Who)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	summary := fmt.Sprintf("Connected to the cloud at %s as device %s (%s).", res.URL, res.Device, res.Role)
	if note != "" {
		summary += " " + note
	}
	return Answer{Summary: summary, Data: res}, nil
}

func (a cloudActions) logout(ctx context.Context, c Call) (Answer, error) {
	if err := a.cloud.Logout(ctx, c.Who); err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Disconnected from the cloud. This Mac polls."}, nil
}

func (a cloudActions) setEnabled(_ context.Context, c Call) (Answer, error) {
	var in struct{ On *bool }
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	if in.On == nil {
		return Answer{}, NotAllowed("Give on: true or false.")
	}
	changed, err := a.cloud.SetEnabled(*in.On, c.Who)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	state := "off"
	if *in.On {
		state = "on"
	}
	summary := "Live updates are " + state + "."
	if !changed {
		summary = "Live updates were " + state + " already."
	}
	return Answer{Summary: summary, Data: map[string]bool{"enabled": *in.On}}, nil
}

func (a cloudActions) status(context.Context, Call) (Answer, error) {
	out, syncText := a.cloud.Status()
	summary := "OverSire Cloud is off."
	if out.Enabled {
		summary = "OverSire Cloud: " + out.State + "."
	}
	if out.Sync != nil {
		summary += " " + syncText
	}
	return Answer{Summary: summary, Data: out}, nil
}

func (a cloudActions) runnerCode(ctx context.Context, _ Call) (Answer, error) {
	hub, code, err := a.cloud.PairingCode(ctx, vendors.DeviceRoleRunner)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: "Made a runner code.", Data: map[string]string{"code": code, "hub": hub}}, nil
}

func hookAnswer(rows []vendors.HookRow) Answer {
	live := 0
	for _, r := range rows {
		if r.InPlace() {
			live++
		}
	}
	return Answer{Summary: fmt.Sprintf("%d of %d webhooks are in place.", live, len(rows)),
		Data: map[string][]vendors.HookRow{"hooks": append([]vendors.HookRow{}, rows...)}}
}

func (a cloudActions) showHooks(ctx context.Context, _ Call) (Answer, error) {
	rows, err := a.hooks.Rows(ctx)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return hookAnswer(rows), nil
}

func (a cloudActions) repairHooks(ctx context.Context, c Call) (Answer, error) {
	var in struct{ Targets []string }
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	rows, err := a.hooks.Repair(ctx, in.Targets)
	if err != nil {
		return Answer{}, moduleError(err)
	}
	return hookAnswer(rows), nil
}

func (a cloudActions) setRetention(ctx context.Context, c Call) (Answer, error) {
	var in struct{ Hours int }
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	if in.Hours < 1 || in.Hours > 720 {
		return Answer{}, NotAllowed("Give hours from 1 to 720.")
	}
	if err := a.cloud.SetRetention(ctx, c.Who, in.Hours); err != nil {
		return Answer{}, moduleError(err)
	}
	return Answer{Summary: fmt.Sprintf("The cloud keeps events for %d h.", in.Hours), Data: map[string]int{"hours": in.Hours}}, nil
}
