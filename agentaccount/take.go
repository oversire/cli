package agentaccount

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/wire"
)

// TakeHome copies the acks and the levels of the old home (group.HomeTaker). The history and the snapshots
// come again from the members. An old home that does not answer gives offline.
func (l *Ledger) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/v1/agent-accounts", nil)
	if err != nil {
		return 0, false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := l.http.Do(req)
	if err != nil {
		l.log.Warn("agentaccount: the old home does not answer; the acks and the levels stay", "home", base, "err", err)
		return 0, true, nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusNotFound {
		return 0, false, nil // an old daemon with no ledger
	}
	if resp.StatusCode != http.StatusOK {
		text := strings.TrimSpace(string(data))
		if len(text) > 200 {
			text = text[:200]
		}
		return 0, false, fmt.Errorf("agentaccount: the old home answered %d %s", resp.StatusCode, text)
	}
	var page wire.AgentAccountsPage
	if err := json.Unmarshal(data, &page); err != nil {
		return 0, false, fmt.Errorf("agentaccount: the answer of the old home is not valid: %w", err)
	}
	l.mu.Lock()
	for _, k := range page.Acks {
		if !slices.ContainsFunc(l.st.Acks, func(o wire.AgentAccountAck) bool { return sameAck(o, k) }) {
			l.st.Acks = append(l.st.Acks, k)
			records++
		}
	}
	page.Levels.Via = ""
	if CheckLevels(page.Levels) == nil && page.Levels != l.st.Levels {
		l.st.Levels = page.Levels
		records++
	}
	rows, err := l.apply(l.clock())
	l.mu.Unlock()
	l.emit(ctx, rows)
	return records, false, err
}
