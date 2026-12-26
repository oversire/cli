package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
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
func (s *Settings) Actions() []app.Action {
	return []app.Action{
		{ID: "alerts.show", Title: "Cloud alerts", Kind: app.ActionRead, Command: "alerts show", Run: s.show,
			Help: "Reads the cloud alert settings, the channels with masked URLs, the reporter and a status line."},
		{ID: "alerts.history", Title: "Cloud alert history", Kind: app.ActionRead, Command: "alerts history", Run: s.history,
			Help: "Reads the alerts of the last days (1 to 7, default 7), newest first, with the reason for each alert that did not go out.",
			Args: []app.ActionArg{{Name: "days", Type: app.ArgInt, Help: "1 to 7. Default 7."}}},
		{ID: "alerts.set", Title: "Change the cloud alerts", Kind: app.ActionSettings, Command: "alerts set", Run: s.set,
			Help: "Changes the cloud alert settings. Give only the fields to change. requests: " + requestList,
			Args: []app.ActionArg{
				{Name: "enabled", Type: app.ArgBool, Help: "Send the alerts."},
				{Name: "delayMin", Type: app.ArgInt, Help: "The minutes that a request waits before the alert: 1 to 1440."},
				{Name: "requests", Type: app.ArgStrings, Help: "The kinds of request: " + requestList},
				{Name: "includeText", Type: app.ArgBool, Help: "Put the question text or the command in the alert."},
			}},
		{ID: "alerts.channelAdd", Title: "Add an alert channel", Kind: app.ActionSettings, Command: "alerts channel add",
			Help:      "Adds a channel, for example a Discord webhook. The cloud seals the URL. The first channel also turns the alerts on. A person runs it.",
			HumanOnly: true, Run: s.channelAdd,
			Args: []app.ActionArg{
				{Name: "kind", Type: app.ArgString, Required: true, Help: "The kind of channel, for example discord."},
				{Name: "name", Type: app.ArgString, Required: true, Help: "The name of the channel, for example #agent-alerts."},
				{Name: "url", Type: app.ArgString, Required: true, Secret: true, Help: "The webhook URL. It is a secret."},
			}},
		{ID: "alerts.channelTest", Title: "Test an alert channel", Kind: app.ActionOutward, Command: "alerts channel test",
			Help:      "Sends a test message to a channel (id), or to a URL before the add (kind and url). The cloud does not keep the URL. A person runs it.",
			HumanOnly: true, Run: s.channelTest,
			Args: []app.ActionArg{
				{Name: "id", Type: app.ArgString, Help: "The channel id."},
				{Name: "kind", Type: app.ArgString, Help: "The kind of channel, with url."},
				{Name: "url", Type: app.ArgString, Secret: true, Help: "The webhook URL, with kind. It is a secret."},
			}},
		{ID: "alerts.channelRemove", Title: "Remove an alert channel", Kind: app.ActionSettings, Command: "alerts channel remove",
			Help:      "Removes a channel. The cloud deletes its sealed URL. A person runs it.",
			HumanOnly: true, Run: s.channelRemove,
			Args: []app.ActionArg{{Name: "id", Type: app.ArgString, Required: true, Help: "The channel id."}}},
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
		return app.NotAllowed(msgNoCloud)
	}
	return cloudError(err)
}

func cloudError(err error) error {
	e, ok := errors.AsType[*app.RemoteError](err)
	if !ok {
		return err
	}
	switch e.Code {
	case 401:
		return errors.New("The cloud refused the device token of this Mac. Connect it again in Settings › Accounts and sync.") //nolint:staticcheck // a person reads the text
	case 404:
		return errors.New("This cloud has no alerts. Update the cloud.") //nolint:staticcheck // a person reads the text
	case 400, 402, 403, 409, 422:
		var body struct{ Error string }
		if json.Unmarshal(e.Body, &body) == nil && body.Error != "" {
			return &refusal{e.Code, body.Error}
		}
	}
	return fmt.Errorf("Cloud answered HTTP %d", e.Code) //nolint:staticcheck // a person reads the text
}

// state reads the settings and the channels. It links the daemon when that is necessary.
func (s *Settings) state(ctx context.Context) (AlertsState, error) {
	var st AlertsState
	err := s.call(ctx, "GET", "/v1/alerts", nil, &st)
	if err == nil {
		s.link(ctx, st)
	}
	return st, err
}

// paid is state with a refusal for a plan with no alerts.
func (s *Settings) paid(ctx context.Context) (AlertsState, error) {
	st, err := s.state(ctx)
	if err == nil && st.Access != AlertAccessOK {
		err = app.NotAllowed("%s", planText(st.Plan))
	}
	return st, err
}

// link gives the daemon a reporter code when the alerts are on and the daemon does not report. The link runs in
// the background: its error shows in the status of the reporter.
func (s *Settings) link(ctx context.Context, st AlertsState) {
	if st.Access != AlertAccessOK || !st.Settings.Enabled {
		return
	}
	// The cloud keeps the last reporter after a person removes its device, so a refused credential also needs a code.
	d := s.o.Reporter.Status().State
	if d == AlertsReporting || st.Reporter != nil && d != AlertsUnpaired && d != AlertsRefused {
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
	hubURL, code, err := s.o.Cloud.PairingCode(ctx, vendors.DeviceRoleReporter)
	if _, noSignIn := errors.AsType[*app.Refusal](err); noSignIn {
		return // signed out since the read
	}
	if err != nil {
		s.o.Reporter.setError(cloudError(err).Error())
		return
	}
	_, err = s.o.Link.Link(ctx, AlertsLink{Hub: hubURL, Code: code, Name: s.o.Name})
	if e, ok := errors.AsType[*PairError](err); ok {
		s.o.Reporter.setError(fmt.Sprintf("The cloud refused the code of %s: %v", s.o.Name, e))
	} else if err != nil {
		s.o.Reporter.setError(fmt.Sprintf("%s did not link: %v", s.o.Name, err))
	}
}

// shownState is the data of alerts.show and alerts.set.
type shownState struct {
	AlertsState
	StatusLine string `json:"statusLine"`
	Error      string `json:"error,omitempty"`
}

func (s *Settings) show(ctx context.Context, _ app.Call) (app.Answer, error) {
	st, err := s.state(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	line := statusLine(st, s.o.Now())
	summary := fmt.Sprintf("Cloud alerts %s: %s", onOff(st.Settings.Enabled), line)
	if st.Access != AlertAccessOK {
		summary = planText(st.Plan)
	}
	return app.Answer{Summary: summary, Data: shownState{st, line, s.o.Reporter.Status().Error}}, nil
}

func (s *Settings) history(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Days *int }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	days := 7
	if in.Days != nil {
		days = *in.Days
	}
	if days < 1 || days > 7 {
		return app.Answer{}, app.NotAllowed("Give 1 to 7 days.")
	}
	if _, err := s.paid(ctx); err != nil {
		return app.Answer{}, err
	}
	var page AlertHistoryPage
	if err := s.call(ctx, "GET", fmt.Sprintf("/v1/alerts/history?days=%d", days), nil, &page); err != nil {
		return app.Answer{}, err
	}
	alerts := "alerts"
	if len(page.Rows) == 1 {
		alerts = "alert"
	}
	return app.Answer{Summary: fmt.Sprintf("%d %s in %d days.", len(page.Rows), alerts, days), Data: page}, nil
}

func (s *Settings) set(ctx context.Context, c app.Call) (app.Answer, error) {
	var p AlertSettingsPatch
	if err := c.Decode(&p); err != nil {
		return app.Answer{}, err
	}
	if p.DelayMin != nil && (*p.DelayMin < 1 || *p.DelayMin > 1440) {
		return app.Answer{}, app.NotAllowed("Give a delay of 1 to 1440 minutes.")
	}
	for _, r := range p.Requests {
		if !slices.Contains(AlertRequests, r) {
			return app.Answer{}, app.NotAllowed("Unknown request %s. Use %s", r, requestList)
		}
	}
	if p.Enabled == nil && p.DelayMin == nil && p.Requests == nil && p.IncludeText == nil {
		return app.Answer{}, app.NotAllowed("Give a field to change: enabled, delayMin, requests or includeText.")
	}
	old, err := s.paid(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	st, err := s.change(ctx, c.Who, old.Settings, p)
	if err != nil {
		return app.Answer{}, err
	}
	summary := fmt.Sprintf("Cloud alerts saved: %s, after %d min.", onOff(st.Settings.Enabled), st.Settings.DelayMin)
	return app.Answer{Summary: summary, Data: shownState{AlertsState: st, StatusLine: statusLine(st, s.o.Now())}}, nil
}

// change saves the patch and writes a row for the fields that are not as in old.
func (s *Settings) change(ctx context.Context, who event.Actor, old AlertSettings, p AlertSettingsPatch) (AlertsState, error) {
	var st AlertsState
	if err := s.call(ctx, "PUT", "/v1/alerts/settings", p, &st); err != nil {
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
		s.o.Cloud.Row(ctx, who, "settings", settings.KindSettingsChanged, "Cloud alerts settings changed from "+who.Machine,
			map[string]any{"section": section, "keys": keys, "from": who.Machine})
	}
	s.link(ctx, st)
	return st, nil
}

func (s *Settings) channelAdd(ctx context.Context, c app.Call) (app.Answer, error) {
	var in AlertChannelAdd
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	in.Name, in.URL = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL)
	switch {
	case in.Kind == "":
		return app.Answer{}, app.NotAllowed("Give the kind, for example discord.")
	case in.Name == "":
		return app.Answer{}, app.NotAllowed("Give the name of the channel.")
	case in.URL == "":
		return app.Answer{}, app.NotAllowed("Give the webhook URL.")
	}
	st, err := s.paid(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	var ch AlertChannel
	if err := s.call(ctx, "POST", "/v1/alerts/channels", in, &ch); err != nil {
		return app.Answer{}, errors.New(noURL(err.Error(), in.URL))
	}
	s.o.Cloud.Row(ctx, c.Who, "alert", KindAlertChannelAdded, fmt.Sprintf("%s alert channel %s added", kindTitle(st, ch.Kind), ch.Name),
		map[string]any{"channel": ch.ID, "kind": ch.Kind, "name": ch.Name})
	// The first channel turns the alerts on. The channel stays when this fails.
	if len(st.Channels) == 0 && !st.Settings.Enabled {
		on := true
		_, _ = s.change(ctx, c.Who, st.Settings, AlertSettingsPatch{Enabled: &on})
	}
	return app.Answer{Summary: fmt.Sprintf("Channel %s added.", ch.Name), Data: ch}, nil
}

func (s *Settings) channelTest(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ ID, Kind, URL string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	in.URL = strings.TrimSpace(in.URL)
	if in.ID == "" && (in.Kind == "" || in.URL == "") {
		return app.Answer{}, app.NotAllowed("Give the channel id, or the kind and the url.")
	}
	st, err := s.paid(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	var r AlertTestResult
	path, body, kind := "/v1/alerts/channels/test", any(AlertChannelTest{Kind: in.Kind, URL: in.URL}), in.Kind
	if in.ID != "" {
		path, body, kind = "/v1/alerts/channels/"+url.PathEscape(in.ID)+"/test", nil, "unknown"
		if ch, ok := channel(st, in.ID); ok {
			kind = ch.Kind
		}
	}
	if err := s.call(ctx, "POST", path, body, &r); err != nil {
		r = AlertTestResult{Message: err.Error()}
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
	s.o.Cloud.Row(ctx, c.Who, "alert", KindAlertChannelTested, fmt.Sprintf("%s alert test %s", kindTitle(st, kind), result), payload)
	if !r.OK {
		return app.Answer{Data: r}, errors.New(r.Message)
	}
	return app.Answer{Summary: r.Message, Data: r}, nil
}

func (s *Settings) channelRemove(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ ID string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if in.ID == "" {
		return app.Answer{}, app.NotAllowed("Give the channel id.")
	}
	st, err := s.paid(ctx)
	if err != nil {
		return app.Answer{}, err
	}
	if err := s.call(ctx, "DELETE", "/v1/alerts/channels/"+url.PathEscape(in.ID), nil, nil); err != nil {
		return app.Answer{}, err
	}
	kind, name := "unknown", in.ID
	if ch, ok := channel(st, in.ID); ok {
		kind, name = ch.Kind, ch.Name
	}
	s.o.Cloud.Row(ctx, c.Who, "alert", KindAlertChannelRemoved, fmt.Sprintf("%s alert channel %s removed", kindTitle(st, kind), name),
		map[string]any{"channel": in.ID, "kind": kind, "name": name})
	return app.Answer{Summary: fmt.Sprintf("Channel %s removed.", in.ID)}, nil
}

func channel(st AlertsState, id string) (AlertChannel, bool) {
	i := slices.IndexFunc(st.Channels, func(c AlertChannel) bool { return c.ID == id })
	if i < 0 {
		return AlertChannel{}, false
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

func kindTitle(st AlertsState, kind string) string {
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
func statusLine(st AlertsState, now time.Time) string {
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
