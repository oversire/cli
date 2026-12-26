package session

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

var ticketKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]*-\d+$`)

// NormalKey gives the key in upper case, or an error when it is not a ticket key.
func NormalKey(key string) (string, error) {
	k := strings.ToUpper(strings.TrimSpace(key))
	if !ticketKey.MatchString(k) {
		return "", fmt.Errorf("%q is not a ticket key (for example OVERSIRE-12)", key)
	}
	return k, nil
}

// TicketSession is one agent session that worked on a ticket.
type TicketSession struct {
	Key     string    `json:"key"`
	Harness string    `json:"harness"`
	Session string    `json:"session"`
	Machine string    `json:"machine"`
	Cwd     string    `json:"cwd"`
	Role    string    `json:"role"` // new, plan or work
	At      time.Time `json:"at"`
	Done    bool      `json:"done,omitempty"`
}
