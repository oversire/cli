package agentaccount

import (
	"cmp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/wire"
)

// foldZAI merges the rows of one z.ai account. z.ai gives no account id, so two keys of one account give two rows.
// Two GLM Coding rows that share a window with the same reset time, to the millisecond, are one account.
// The row with a secret origin keeps its id, else the lowest id. The numbers come from the newest read.
func foldZAI(accounts []wire.AgentAccount) []wire.AgentAccount {
	var zai []int
	for i, a := range accounts {
		if a.Limits != nil && strings.HasPrefix(a.Plan, agent.ZAIPlanPrefix) {
			zai = append(zai, i)
		}
	}
	if len(zai) < 2 {
		return accounts
	}
	group := map[int]int{} // index to the index of its group
	for n, i := range zai {
		group[i] = i
		for _, j := range zai[:n] {
			if oneZAIAccount(accounts[i], accounts[j]) {
				group[i] = group[j]
				break
			}
		}
	}
	members := map[int][]wire.AgentAccount{}
	for _, i := range zai {
		members[group[i]] = append(members[group[i]], accounts[i])
	}
	out := make([]wire.AgentAccount, 0, len(accounts))
	for i, a := range accounts {
		g, ok := group[i]
		switch {
		case !ok:
			out = append(out, a)
		case g == i:
			out = append(out, mergeZAI(members[g]))
		}
	}
	return out
}

func oneZAIAccount(a, b wire.AgentAccount) bool {
	for _, w := range a.Limits.Windows {
		for _, v := range b.Limits.Windows {
			if w.Ref() == v.Ref() && w.ResetsAt != nil && v.ResetsAt != nil && w.ResetsAt.Equal(*v.ResetsAt) {
				return true
			}
		}
	}
	return false
}

func mergeZAI(rows []wire.AgentAccount) wire.AgentAccount {
	if len(rows) == 1 {
		return rows[0]
	}
	hasSecret := func(a wire.AgentAccount) bool {
		return slices.ContainsFunc(a.Origins, func(o wire.AgentAccountOrigin) bool { return o.Kind == wire.OriginSecret })
	}
	keep := slices.MinFunc(rows, func(a, b wire.AgentAccount) int {
		if sa, sb := hasSecret(a), hasSecret(b); sa != sb {
			if sa {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	newest := slices.MaxFunc(rows, func(a, b wire.AgentAccount) int { return a.ReadAt.Compare(b.ReadAt) })
	acc := keep
	acc.Limits, acc.Level, acc.ReadAt, acc.Source, acc.Error = newest.Limits, newest.Level, newest.ReadAt, newest.Source, newest.Error
	acc.Origins = slices.Clone(keep.Origins)
	acc.Machines = slices.Clone(keep.Machines)
	for _, r := range rows {
		for _, o := range r.Origins {
			if !slices.Contains(acc.Origins, o) {
				acc.Origins = append(acc.Origins, o)
			}
		}
		for _, m := range r.Machines {
			if !slices.Contains(acc.Machines, m) {
				acc.Machines = append(acc.Machines, m)
			}
		}
	}
	slices.SortFunc(acc.Origins, compareOrigins)
	slices.Sort(acc.Machines)
	return acc
}
