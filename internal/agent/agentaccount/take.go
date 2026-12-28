package agentaccount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
)

// TakeHome copies the acks and the levels of the old home (fleet.HomeTaker). The history and the snapshots
// come again from the members. An old home that does not answer gives offline.
func (l *Ledger) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	// The raw answer: a 2xx answer with no body leaves it empty, and that is not a page.
	var raw json.RawMessage
	err = l.remote.Do(ctx, "GET", strings.TrimRight(base, "/")+"/v1/agent-accounts", token, nil, &raw)
	if answer, ok := errors.AsType[*fleet.RemoteError](err); ok {
		if answer.Code == 404 {
			return 0, false, nil // an old daemon with no ledger
		}
		text := strings.TrimSpace(string(answer.Body))
		return 0, false, fmt.Errorf("agentaccount: the old home answered %d %s", answer.Code, text[:min(len(text), 200)])
	}
	if errors.Is(err, fleet.ErrDown) {
		l.log.WarnContext(ctx, "agentaccount: the old home does not answer; the acks and the levels stay", "home", base, "err", err)
		return 0, true, nil
	}
	var page agent.AgentAccountsPage
	if err == nil {
		err = json.Unmarshal(raw, &page)
	} else if !errors.Is(err, fleet.ErrBadAnswer) {
		return 0, false, err // the request did not go out
	}
	if err != nil {
		return 0, false, fmt.Errorf("agentaccount: the answer of the old home is not valid: %w", err)
	}
	l.mu.Lock()
	for _, k := range page.Acks {
		if !slices.ContainsFunc(l.st.Acks, func(o agent.AgentAccountAck) bool { return sameAck(o, k) }) {
			l.st.Acks = append(l.st.Acks, k)
			records++
		}
	}
	page.Levels.Via = ""
	if CheckLevels(page.Levels) == nil && page.Levels != l.st.Levels {
		l.st.Levels = page.Levels
		records++
	}
	rows := l.apply(l.clock())
	l.mu.Unlock()
	err = l.save(ctx)
	l.emit(ctx, rows)
	return records, false, err
}
