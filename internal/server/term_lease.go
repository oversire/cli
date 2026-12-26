package server

import (
	"sync"
	"time"

	"github.com/oversire/cli/internal/session"
)

// leaseIdle is how long a holder keeps the size with no input.
const leaseIdle = 10 * time.Minute

// holderSink gets the holder as the member sees it.
type holderSink interface{ leaseChanged(session.LeaseHolder) }

// sizeLeases keeps the one size holder of each session.
type sizeLeases struct {
	mu  sync.Mutex
	now func() time.Time
	by  map[string]*sizeLease
}

type sizeLease struct {
	members   map[holderSink]struct{}
	holder    holderSink // nil: none or desktop
	desktop   bool
	lastInput time.Time
}

func newSizeLeases(now func() time.Time) *sizeLeases {
	return &sizeLeases{now: now, by: map[string]*sizeLease{}}
}

func (l *sizeLeases) join(id string, m holderSink) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ls := l.by[id]
	if ls == nil {
		ls = &sizeLease{members: map[holderSink]struct{}{}}
		l.by[id] = ls
	}
	ls.members[m] = struct{}{}
	m.leaseChanged(ls.holderFor(m))
}

// leave tells if m held the size.
func (l *sizeLeases) leave(id string, m holderSink) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	ls := l.by[id]
	if ls == nil {
		return false
	}
	delete(ls.members, m)
	held := ls.holder == m
	if held {
		ls.holder = nil
		ls.notify()
	}
	if len(ls.members) == 0 {
		delete(l.by, id)
	}
	return held
}

func (l *sizeLeases) take(id string, m holderSink) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ls := l.by[id]; ls != nil {
		changed := ls.holder != m
		ls.holder, ls.desktop, ls.lastInput = m, false, l.now()
		if changed {
			ls.notify()
		}
	}
}

// release tells if m held the size.
func (l *sizeLeases) release(id string, m holderSink) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	ls := l.by[id]
	if ls == nil || ls.holder != m {
		return false
	}
	ls.holder = nil
	ls.notify()
	return true
}

// takeBack is the runtime UI that took the size.
func (l *sizeLeases) takeBack(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ls := l.by[id]; ls != nil && !ls.desktop {
		ls.holder, ls.desktop = nil, true
		ls.notify()
	}
}

func (l *sizeLeases) touch(id string, m holderSink) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ls := l.by[id]; ls != nil && ls.holder == m {
		ls.lastInput = l.now()
	}
}

// expired releases the size of m after leaseIdle with no input, and tells if it did.
func (l *sizeLeases) expired(id string, m holderSink) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	ls := l.by[id]
	if ls == nil || ls.holder != m || l.now().Sub(ls.lastInput) < leaseIdle {
		return false
	}
	ls.holder = nil
	ls.notify()
	return true
}

func (ls *sizeLease) holderFor(m holderSink) session.LeaseHolder {
	switch {
	case ls.holder == m:
		return session.HolderYou
	case ls.holder != nil:
		return session.HolderOther
	case ls.desktop:
		return session.HolderDesktop
	}
	return session.HolderNone
}

func (ls *sizeLease) notify() {
	for m := range ls.members {
		m.leaseChanged(ls.holderFor(m))
	}
}
