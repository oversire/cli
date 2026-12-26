package agentaccount

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"
)

// Login is one harness login on this machine.
type Login struct {
	// Harness is the visor harness name. It can be a variant.
	Harness string
	// Base is the agent-wire harness of a variant. Empty: the same as Harness.
	Base string
	// Home is agent.OriginHomeUser, or the visor harness name of a separate login.
	Home string
	// Ready: installed and logged in.
	Ready bool
}

func (l Login) base() string { return cmp.Or(l.Base, l.Harness) }

func (l Login) key() string { return l.Harness + "/" + l.Home }

// Logins reads the harness logins of this machine (*VisorLogins).
type Logins interface {
	// Logins lists the logins of the visor harnesses.
	Logins(ctx context.Context) ([]Login, error)
	// Cached gives the last account that the visor keeps. It starts no process.
	Cached(ctx context.Context, l Login) (agentwire.Account, bool)
	// Read reads now: a live session first, else a short child.
	Read(ctx context.Context, l Login) (agentwire.Account, error)
	// Binary gives the program of an installed harness.
	Binary(ctx context.Context, harness string) (path string, ok bool)
}

// SessionAccounts reads the account of a visor session (*VisorLogins).
type SessionAccounts interface {
	SessionAccount(ctx context.Context, visorSession string) (agentwire.Account, error)
}

// MachineLogins is the reader of the logins and the sessions of this machine. It is nil on Windows.
type MachineLogins interface {
	Logins
	SessionAccounts
	// Tap queues one visor event. It never blocks.
	Tap(e agentvisor.Event)
	// Run works through the queue of Tap and tells b.
	Run(ctx context.Context, b *Book) error
}

// maxMessage is the length limit of error.message, in runes.
const maxMessage = 300

// toRow makes the row of one read. With an error, the row keeps the limits of last.
// ok is false when the account has no id.
func toRow(a agentwire.Account, err error, last *agent.AgentAccount, origins []agent.AgentAccountOrigin, machine string, src agent.AgentAccountSource, lv agent.AgentLimitLevels, now time.Time, scrub *scrubber) (agent.AgentAccount, bool) {
	if a.ID == "" && last != nil {
		a.ID = last.ID
	}
	if a.ID == "" {
		return agent.AgentAccount{}, false
	}
	row := agent.AgentAccount{
		ID:       a.ID,
		Harness:  string(a.Harness),
		Login:    loginOf(a.Login),
		Plan:     a.Plan,
		Origins:  slices.Clone(origins),
		Machines: []string{},
		ReadAt:   a.ReadAt,
		Source:   src,
	}
	if machine != "" {
		row.Machines = []string{machine}
	}
	if row.Origins == nil {
		row.Origins = []agent.AgentAccountOrigin{}
	}
	if row.ReadAt.IsZero() || err != nil {
		row.ReadAt = now
	}
	row.ReadAt = row.ReadAt.UTC()
	switch {
	case err == nil:
		row.Limits = limitsOf(a.Limits)
	case errors.Is(err, agentwire.ErrUnsupported):
		row.Error = &agent.AgentAccountError{Code: agent.AccountErrUnsupported}
	case errors.Is(err, agentwire.ErrLimitsUnavailable):
		row.Error = &agent.AgentAccountError{Code: agent.AccountErrUnavailable}
	default:
		row.Error = &agent.AgentAccountError{Code: agent.AccountErrFailed, Message: scrub.line(err.Error())}
	}
	if err != nil && last != nil {
		row.Harness = cmp.Or(row.Harness, last.Harness)
		row.Plan = cmp.Or(row.Plan, last.Plan)
		if row.Login == agent.AgentLoginUnknown {
			row.Login = last.Login
		}
		if row.Error.Code == agent.AccountErrFailed {
			row.Limits = last.Limits
		}
	}
	return withLevels(row, lv), true
}

// withLevels sets the window levels and the level of the row.
func withLevels(row agent.AgentAccount, lv agent.AgentLimitLevels) agent.AgentAccount {
	windows, level := AccountLevel(row.Limits, lv)
	if row.Limits != nil {
		row.Limits = &agent.AgentLimits{Rejected: row.Limits.Rejected, Windows: windows}
	}
	row.Level = level
	return row
}

func loginOf(k agentwire.LoginKind) agent.AgentLogin {
	switch k {
	case agentwire.LoginSubscription, agentwire.LoginAPIKey, agentwire.LoginToken:
		return agent.AgentLogin(k)
	}
	return agent.AgentLoginUnknown
}

func limitsOf(l *agentwire.Limits) *agent.AgentLimits {
	if l == nil {
		return nil
	}
	out := &agent.AgentLimits{Rejected: l.Rejected, Windows: make([]agent.AgentLimitWindow, 0, len(l.Windows))}
	for _, w := range l.Windows {
		ww := agent.AgentLimitWindow{Key: w.Key, Scope: w.Scope, Minutes: w.Minutes, UsedPercent: w.UsedPercent, Below: w.Below}
		if !w.ResetsAt.IsZero() {
			t := w.ResetsAt.UTC()
			ww.ResetsAt = &t
		}
		out.Windows = append(out.Windows, ww)
	}
	return out
}

// fallbackID is the id of a login whose harness gives no account id.
func fallbackID(machine string, l Login) string {
	sum := sha256.Sum256([]byte(machine + "/" + l.Home + "/" + l.Harness))
	return "m-" + hex.EncodeToString(sum[:])[:16]
}

// scrubber removes email addresses, tokens and env values from error text.
type scrubber struct {
	env *strings.Replacer
}

var (
	emailRE  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	assignRE = regexp.MustCompile(`\b([A-Z][A-Z0-9_]{2,})=\S+`)
	tokenRE  = regexp.MustCompile(`(?i)\b(bearer\s+\S+|(sk|xai|gh[pousr])[-_][A-Za-z0-9_-]{8,})`)
)

// minEnvValue is the shortest env value that the scrubber replaces. Shorter values give false hits.
const minEnvValue = 8

// newScrubber replaces each env value (KEY=value) of 8 or more characters with $KEY.
func newScrubber(environ []string) *scrubber {
	type pair struct{ key, value string }
	var pairs []pair
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && k != "" && len(v) >= minEnvValue {
			pairs = append(pairs, pair{k, v})
		}
	}
	// The longest value first, so a value that holds another one goes as one.
	slices.SortFunc(pairs, func(a, b pair) int { return cmp.Compare(len(b.value), len(a.value)) })
	args := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.value, "$"+p.key)
	}
	return &scrubber{env: strings.NewReplacer(args...)}
}

// line gives the first line of s with no secret, at most maxMessage runes.
func (s *scrubber) line(text string) string {
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	if s != nil && s.env != nil {
		text = s.env.Replace(text)
	}
	text = emailRE.ReplaceAllString(text, "<email>")
	text = assignRE.ReplaceAllString(text, "$1=<hidden>")
	text = tokenRE.ReplaceAllString(text, "<hidden>")
	return app.ClipWithEllipsis(strings.TrimSpace(text), maxMessage)
}
