package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/session"
)

// HookInstaller reads, adds and removes our hooks in the configs of the harnesses (hooks.Installer).
type HookInstaller interface {
	Status() []session.HarnessHooks
	Install(harnesses ...string) ([]session.HarnessHooks, error)
	Remove(harnesses ...string) error
}

// HookSwitches reads and writes the hook switches of this machine (hooks.Settings).
type HookSwitches interface {
	Get() (session.HookSettings, error)
	Set(v session.HookSettings) (session.HookSettings, error)
}

const maxHookSettingsBody = 4 << 10

// HookRoutes let the app on this machine read, install and remove the hooks after the user agrees, and set the hook
// switches. All are loopback only. Each error of these routes is a 400.
func HookRoutes(installer HookInstaller, switches HookSwitches) []Route {
	h := hookRoutes{installer, switches}
	return []Route{
		{Pattern: "GET /v1/hooks/install", Access: LoopbackOnly, Handle: h.status},
		{Pattern: "POST /v1/hooks/install", Access: LoopbackOnly, Handle: h.install},
		{Pattern: "GET /v1/hooks/settings", Access: LoopbackOnly, Handle: h.settings},
		{Pattern: "PUT /v1/hooks/settings", Access: LoopbackOnly, Handle: h.setSettings},
		{Pattern: "DELETE /v1/hooks/install", Access: LoopbackOnly, Handle: h.remove},
	}
}

type hookRoutes struct {
	installer HookInstaller
	switches  HookSwitches
}

func (h hookRoutes) status(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, h.installer.Status())
}

func (h hookRoutes) install(w http.ResponseWriter, r *http.Request) {
	names, err := hookNames(r)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := h.installer.Install(names...)
	replyHooks(w, st, err)
}

func (h hookRoutes) remove(w http.ResponseWriter, r *http.Request) {
	names, err := hookNames(r)
	if err == nil {
		err = h.installer.Remove(names...)
	}
	replyHooks(w, h.installer.Status(), err)
}

func (h hookRoutes) settings(w http.ResponseWriter, _ *http.Request) {
	v, err := h.switches.Get()
	replyHooks(w, v, err)
}

func (h hookRoutes) setSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CIRedirect     *bool `json:"ciRedirect"`
		VerifyRedirect *bool `json:"verifyRedirect"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHookSettingsBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	if err == nil && in.CIRedirect == nil {
		err = errors.New("ciRedirect is missing")
	}
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := h.switches.Set(session.HookSettings{CIRedirect: *in.CIRedirect, VerifyRedirect: in.VerifyRedirect})
	replyHooks(w, v, err)
}

// hookNames gives the harnesses of the body. An empty body means all.
func hookNames(r *http.Request) ([]string, error) {
	var b struct {
		Harnesses []string `json:"harnesses"`
	}
	if r.ContentLength == 0 {
		return nil, nil
	}
	err := json.NewDecoder(r.Body).Decode(&b)
	return b.Harnesses, err
}

func replyHooks(w http.ResponseWriter, v any, err error) {
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, v)
}
