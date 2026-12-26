package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/hub"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	linkEvery = 10 * time.Minute
	// The section of the settings.changed rows.
	section     = "cloudAlerts"
	msgNoCloud  = "This machine is not connected to the cloud. Run oversire cloud login."
	requestList = "permission, question, plan, turnQuestion or verifyQueue."
)

// SettingsOptions configures Settings. All fields are necessary.
type SettingsOptions struct {
	Cloud    *vendors.Cloud // the sign-in of the home machine; it also writes the rows
	Link     *Pairing
	Reporter *Reporter
	Now      func() time.Time
	Name     string // the name of this machine
}

// Settings reads and changes the cloud alerts of the account (OVERSIRE-1280). When the alerts are on and the
// daemon does not report, it also links the daemon as the reporter.
type Settings struct {
	o SettingsOptions

	mu     sync.Mutex
	linked time.Time // the last try to link
}

func NewSettings(o SettingsOptions) *Settings { return &Settings{o: o} }

// Actions gives the alert entries of the table of actions.
func (s *Settings) Actions() []action.Spec {
	return []action.Spec{
		{ID: "alerts.show", Title: "Cloud alerts", Kind: action.Read, Command: "alerts show", Run: s.show,
			Help: "Reads the cloud alert settings, the channels with masked URLs, the reporter and a status line."},
		{ID: "alerts.history", Title: "Cloud alert history", Kind: action.Read, Command: "alerts history", Run: s.history,
			Help: "Reads the alerts of the last days (1 to 7, default 7), newest first, with the reason for each alert that did not go out.",
			Args: []action.Arg{{Name: "days", Type: action.Int, Help: "1 to 7. Default 7."}}},
		{ID: "alerts.set", Title: "Change the cloud alerts", Kind: action.Settings, Command: "alerts set", Run: s.set,
			Help: "Changes the cloud alert settings. Give only the fields to change. requests: " + requestList,
			Args: []action.Arg{
				{Name: "enabled", Type: action.Bool, Help: "Send the alerts."},
				{Name: "delayMin", Type: action.Int, Help: "The minutes that a request waits before the alert: 1 to 1440."},
				{Name: "requests", Type: action.Strings, Help: "The kinds of request: " + requestList},
				{Name: "includeText", Type: action.Bool, Help: "Put the question text or the command in the alert."},
			}},
		{ID: "alerts.channelAdd", Title: "Add an alert channel", Kind: action.Settings, Command: "alerts channel add",
			Help:      "Adds a channel, for example a Discord webhook. The cloud seals the URL. The first channel also turns the alerts on. A person runs it.",
			HumanOnly: true, Run: s.channelAdd,
			Args: []action.Arg{
				{Name: "kind", Type: action.String, Required: true, Help: "The kind of channel, for example discord."},
				{Name: "name", Type: action.String, Required: true, Help: "The name of the channel, for example #agent-alerts."},
				{Name: "url", Type: action.String, Required: true, Secret: true, Help: "The webhook URL. It is a secret."},
			}},
		{ID: "alerts.channelTest", Title: "Test an alert channel", Kind: action.Outward, Command: "alerts channel test",
			Help:      "Sends a test message to a channel (id), or to a URL before the add (kind and url). The cloud does not keep the URL. A person runs it.",
			HumanOnly: true, Run: s.channelTest,
			Args: []action.Arg{
				{Name: "id", Type: action.String, Help: "The channel id."},
				{Name: "kind", Type: action.String, Help: "The kind of channel, with url."},
				{Name: "url", Type: action.String, Secret: true, Help: "The webhook URL, with kind. It is a secret."},
			}},
		{ID: "alerts.channelRemove", Title: "Remove an alert channel", Kind: action.Settings, Command: "alerts channel remove",
			Help:      "Removes a channel. The cloud deletes its sealed URL. A person runs it.",
			HumanOnly: true, Run: s.channelRemove,
			Args: []action.Arg{{Name: "id", Type: action.String, Required: true, Help: "The channel id."}}},
	}
}

// refusal is a refusal of the cloud with its text.
type refusal struct {
	code int
	text string
}

func (e *refusal) Error() string { return e.text }

// call sends one request to the hub with the client token. An error has the text for the user.
func (s *Settings) call(ctx context.Context, method, path string, in, out any) error {
	err := s.o.Cloud.Call(ctx, method, path, in, out)
	if _, noSignIn := errors.AsType[*app.Refusal](err); noSignIn {
		return action.NotAllowed(msgNoCloud)
	}
	return cloudError(err)
}

func cloudError(err error) error {
	e, ok := errors.AsType[*hub.StatusError](err)
	if !ok {
		return err
	}
	switch e.Code {
	case http.StatusUnauthorized:
		return errors.New("The cloud refused the device token of this Mac. Connect it again in Settings › Accounts and sync.")
	case http.StatusNotFound:
		return errors.New("This cloud has no alerts. Update the cloud.")
	case http.StatusBadRequest, http.StatusPaymentRequired, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity:
		var body struct{ Error string }
		if json.Unmarshal([]byte(e.Text), &body) == nil && body.Error != "" {
			return &refusal{e.Code, body.Error}
		}
	}
	return fmt.Errorf("Cloud answered HTTP %d", e.Code)
}

// state reads the settings and the channels. It links the daemon when that is necessary.
func (s *Settings) state(ctx context.Context) (wire.AlertsState, error) {
	var st wire.AlertsState
	err := s.call(ctx, http.MethodGet, "/v1/alerts", nil, &st)
	if err == nil {
		s.link(ctx, st)
	}
	return st, err
}

// paid is state with a refusal for a plan with no alerts.
func (s *Settings) paid(ctx context.Context) (wire.AlertsState, error) {
	st, err := s.state(ctx)
	if err == nil && st.Access != wire.AlertAccessOK {
		err = action.NotAllowed("%s", planText(st.Plan))
	}
	return st, err
}

// link gives the daemon a reporter code when the alerts are on and the daemon does not report. The link runs in
// the background: its error shows in the status of the reporter.
func (s *Settings) link(ctx context.Context, st wire.AlertsState) {
	if st.Access != wire.AlertAccessOK || !st.Settings.Enabled {
		return
	}
	// The cloud keeps the last reporter after a person removes its device, so a refused credential also needs a code.
	d := s.o.Reporter.Status().State
	if d == wire.AlertsReporting || st.Reporter != nil && d != wire.AlertsUnpaired && d != wire.AlertsRefused {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.o.Now(); now.Sub(s.linked) >= linkEvery {
		s.linked = now
		go s.pair(context.WithoutCancel(ctx))
	}
}

func (s *Settings) pair(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	hubURL, code, err := s.o.Cloud.PairingCode(ctx, wire.DeviceRoleReporter)
	if _, noSignIn := errors.AsType[*app.Refusal](err); noSignIn {
		return // signed out since the read
	}
	if err != nil {
		s.o.Reporter.setError(cloudError(err).Error())
		return
	}
	_, err = s.o.Link.Link(ctx, wire.AlertsLink{Hub: hubURL, Code: code, Name: s.o.Name})
	if e, ok := errors.AsType[*pairError](err); ok {
		s.o.Reporter.setError(fmt.Sprintf("The cloud refused the code of %s: %v", s.o.Name, e))
	} else if err != nil {
		s.o.Reporter.setError(fmt.Sprintf("%s did not link: %v", s.o.Name, err))
	}
}

// shownState is the data of alerts.show and alerts.set.
type shownState struct {
	wire.AlertsState
	StatusLine string `json:"statusLine"`
	Error      string `json:"error,omitempty"`
}

func (s *Settings) show(ctx context.Context, _ action.Call) (action.Answer, error) {
	st, err := s.state(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	line := statusLine(st, s.o.Now())
	summary := fmt.Sprintf("Cloud alerts %s: %s", onOff(st.Settings.Enabled), line)
	if st.Access != wire.AlertAccessOK {
		summary = planText(st.Plan)
	}
	return action.Answer{Summary: summary, Data: shownState{st, line, s.o.Reporter.Status().Error}}, nil
}

func (s *Settings) history(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Days *int }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	days := 7
	action.Set(&days, in.Days)
	if days < 1 || days > 7 {
		return action.Answer{}, action.NotAllowed("Give 1 to 7 days.")
	}
	if _, err := s.paid(ctx); err != nil {
		return action.Answer{}, err
	}
	var page wire.AlertHistoryPage
	if err := s.call(ctx, http.MethodGet, fmt.Sprintf("/v1/alerts/history?days=%d", days), nil, &page); err != nil {
		return action.Answer{}, err
	}
	alerts := "alerts"
	if len(page.Rows) == 1 {
		alerts = "alert"
	}
	return action.Answer{Summary: fmt.Sprintf("%d %s in %d days.", len(page.Rows), alerts, days), Data: page}, nil
}

func (s *Settings) set(ctx context.Context, c action.Call) (action.Answer, error) {
	var p wire.AlertSettingsPatch
	if err := c.Decode(&p); err != nil {
		return action.Answer{}, err
	}
	if p.DelayMin != nil && (*p.DelayMin < 1 || *p.DelayMin > 1440) {
		return action.Answer{}, action.NotAllowed("Give a delay of 1 to 1440 minutes.")
	}
	for _, r := range p.Requests {
		if !slices.Contains(wire.AlertRequests, r) {
			return action.Answer{}, action.NotAllowed("Unknown request %s. Use %s", r, requestList)
		}
	}
	if p.Enabled == nil && p.DelayMin == nil && p.Requests == nil && p.IncludeText == nil {
		return action.Answer{}, action.NotAllowed("Give a field to change: enabled, delayMin, requests or includeText.")
	}
	old, err := s.paid(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	st, err := s.change(ctx, c.Who, old.Settings, p)
	if err != nil {
		return action.Answer{}, err
	}
	summary := fmt.Sprintf("Cloud alerts saved: %s, after %d min.", onOff(st.Settings.Enabled), st.Settings.DelayMin)
	return action.Answer{Summary: summary, Data: shownState{AlertsState: st, StatusLine: statusLine(st, s.o.Now())}}, nil
}

// change saves the patch and writes a row for the fields that are not as in old.
func (s *Settings) change(ctx context.Context, who server.Who, old wire.AlertSettings, p wire.AlertSettingsPatch) (wire.AlertsState, error) {
	var st wire.AlertsState
	if err := s.call(ctx, http.MethodPut, "/v1/alerts/settings", p, &st); err != nil {
		return st, err
	}
	var keys []string
	if p.Enabled != nil && *p.Enabled != old.Enabled {
		keys = append(keys, "enabled")
	}
	if p.DelayMin != nil && *p.DelayMin != old.DelayMin {
		keys = append(keys, "delayMin")
	}
	if p.Requests != nil && !slices.Equal(p.Requests, old.Requests) {
		keys = append(keys, "requests")
	}
	if p.IncludeText != nil && *p.IncludeText != old.IncludeText {
		keys = append(keys, "includeText")
	}
	if len(keys) > 0 {
		s.o.Cloud.Row(ctx, who, "settings", wire.KindSettingsChanged, "Cloud alerts settings changed from "+who.Machine,
			map[string]any{"section": section, "keys": keys, "from": who.Machine})
	}
	s.link(ctx, st)
	return st, nil
}

func (s *Settings) channelAdd(ctx context.Context, c action.Call) (action.Answer, error) {
	var in wire.AlertChannelAdd
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	in.Name, in.URL = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL)
	switch {
	case in.Kind == "":
		return action.Answer{}, action.NotAllowed("Give the kind, for example discord.")
	case in.Name == "":
		return action.Answer{}, action.NotAllowed("Give the name of the channel.")
	case in.URL == "":
		return action.Answer{}, action.NotAllowed("Give the webhook URL.")
	}
	st, err := s.paid(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	var ch wire.AlertChannel
	if err := s.call(ctx, http.MethodPost, "/v1/alerts/channels", in, &ch); err != nil {
		return action.Answer{}, errors.New(noURL(err.Error(), in.URL))
	}
	s.o.Cloud.Row(ctx, c.Who, "alert", wire.KindAlertChannelAdded, fmt.Sprintf("%s alert channel %s added", kindTitle(st, ch.Kind), ch.Name),
		map[string]any{"channel": ch.ID, "kind": ch.Kind, "name": ch.Name})
	// The first channel turns the alerts on. The channel stays when this fails.
	if len(st.Channels) == 0 && !st.Settings.Enabled {
		on := true
		_, _ = s.change(ctx, c.Who, st.Settings, wire.AlertSettingsPatch{Enabled: &on})
	}
	return action.Answer{Summary: fmt.Sprintf("Channel %s added.", ch.Name), Data: ch}, nil
}

func (s *Settings) channelTest(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ ID, Kind, URL string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	in.URL = strings.TrimSpace(in.URL)
	if in.ID == "" && (in.Kind == "" || in.URL == "") {
		return action.Answer{}, action.NotAllowed("Give the channel id, or the kind and the url.")
	}
	st, err := s.paid(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	var r wire.AlertTestResult
	path, body, kind := "/v1/alerts/channels/test", any(wire.AlertChannelTest{Kind: in.Kind, URL: in.URL}), in.Kind
	if in.ID != "" {
		path, body, kind = "/v1/alerts/channels/"+url.PathEscape(in.ID)+"/test", nil, "unknown"
		if ch, ok := channel(st, in.ID); ok {
			kind = ch.Kind
		}
	}
	if err := s.call(ctx, http.MethodPost, path, body, &r); err != nil {
		r = wire.AlertTestResult{Message: err.Error()}
		if e, ok := errors.AsType[*refusal](err); ok {
			r.Status = e.code
		}
	}
	r.Message = noURL(r.Message, in.URL)
	payload := map[string]any{"kind": kind, "ok": r.OK}
	if in.ID != "" {
		payload["channel"] = in.ID
	}
	if r.Status != 0 {
		payload["status"] = r.Status
	}
	result := "failed"
	if r.OK {
		result = "sent"
	}
	s.o.Cloud.Row(ctx, c.Who, "alert", wire.KindAlertChannelTested, fmt.Sprintf("%s alert test %s", kindTitle(st, kind), result), payload)
	if !r.OK {
		return action.Answer{Data: r}, errors.New(r.Message)
	}
	return action.Answer{Summary: r.Message, Data: r}, nil
}

func (s *Settings) channelRemove(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ ID string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.ID == "" {
		return action.Answer{}, action.NotAllowed("Give the channel id.")
	}
	st, err := s.paid(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	if err := s.call(ctx, http.MethodDelete, "/v1/alerts/channels/"+url.PathEscape(in.ID), nil, nil); err != nil {
		return action.Answer{}, err
	}
	kind, name := "unknown", in.ID
	if ch, ok := channel(st, in.ID); ok {
		kind, name = ch.Kind, ch.Name
	}
	s.o.Cloud.Row(ctx, c.Who, "alert", wire.KindAlertChannelRemoved, fmt.Sprintf("%s alert channel %s removed", kindTitle(st, kind), name),
		map[string]any{"channel": in.ID, "kind": kind, "name": name})
	return action.Answer{Summary: fmt.Sprintf("Channel %s removed.", in.ID)}, nil
}

func channel(st wire.AlertsState, id string) (wire.AlertChannel, bool) {
	i := slices.IndexFunc(st.Channels, func(c wire.AlertChannel) bool { return c.ID == id })
	if i < 0 {
		return wire.AlertChannel{}, false
	}
	return st.Channels[i], true
}

// noURL takes the webhook URL out of a text of the cloud.
func noURL(text, u string) string {
	if u == "" {
		return text
	}
	return strings.ReplaceAll(text, u, "[url]")
}

func kindTitle(st wire.AlertsState, kind string) string {
	for _, k := range st.Kinds {
		if k.Kind == kind {
			return k.Title
		}
	}
	return capital(kind)
}

func capital(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func planName(plan string) string { return capital(cmp.Or(plan, "free")) }

func planText(plan string) string {
	return "Cloud alerts are in the paid plans. Your plan: " + planName(plan) + "."
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// statusLine is for example "Sends through OverSire cloud · Pro plan · 3 machines report their waits · last
// report from mbp 20 s ago".
func statusLine(st wire.AlertsState, now time.Time) string {
	line := "Sends through OverSire cloud · " + planName(st.Plan) + " plan"
	r := st.Reporter
	if r == nil {
		return line + " · No machine reports its waits yet"
	}
	machines := "1 machine reports its waits"
	if n := len(r.Machines); n > 1 {
		machines = fmt.Sprintf("%d machines report their waits", n)
	}
	return fmt.Sprintf("%s · %s · last report from %s %s ago", line, machines, r.Machine, age(now.Sub(r.LastReportAt)))
}

func age(d time.Duration) string {
	switch s := max(0, int(d.Seconds())); {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s < 3600:
		return fmt.Sprintf("%d min", s/60)
	case s < 86400:
		return fmt.Sprintf("%d h", s/3600)
	default:
		return fmt.Sprintf("%d d", s/86400)
	}
}
