package server

import "github.com/oversire/cli/internal/notify"

// Viewer gives the rights of the caller for the buttons of a notice.
func (c Caller) Viewer() notify.Viewer {
	return notify.Viewer{ReadOnly: c.ReadOnly(), Loopback: c.Loopback}
}

// screenServer is the part of the daemon server that knows the clients.
type screenServer interface {
	Screens() []Screen
	SendScreen(id uint64, msg any) bool
	OnScreen(fn func(Screen))
}

// NotifyClients gives the clients of the server to the notify modules.
type NotifyClients struct{ srv screenServer }

func NewNotifyClients(srv screenServer) NotifyClients { return NotifyClients{srv} }

func (c NotifyClients) Screens() []notify.Screen {
	var out []notify.Screen
	for _, s := range c.srv.Screens() {
		out = append(out, s.notify())
	}
	return out
}

func (c NotifyClients) SendScreen(id uint64, msg any) bool { return c.srv.SendScreen(id, msg) }

// OnScreen adds fn, which runs after a client sent its state. fn must not block.
func (c NotifyClients) OnScreen(fn func(notify.Screen)) {
	c.srv.OnScreen(func(s Screen) { fn(s.notify()) })
}

func (s Screen) notify() notify.Screen {
	return notify.Screen{ID: s.ID, Notices: s.Notices, Stream: s.Stream, Viewer: s.Caller.Viewer()}
}
