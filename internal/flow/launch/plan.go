package launch

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// maxPlan is the most items of one Plan session.
const maxPlan = 20

// Plan starts one Plan session for the items of keys, of one project, in the order of keys (OVERSIRE-1088). The agent
// of step 1 of the Plan runbook plans them. why is one sentence of the prompt.
func (d *Desk) Plan(ctx context.Context, who event.Actor, keys []string, why string) (Started, error) {
	keys = planKeys(keys)
	switch {
	case len(keys) == 0:
		return Started{}, app.NotAllowed("Give at least one item key.")
	case len(keys) > maxPlan:
		return Started{}, app.NotAllowed("Plan together takes at most %d items. Give fewer keys.", maxPlan)
	}
	first, err := d.o.Board.Item(keys[0])
	if err != nil {
		return Started{}, err
	}
	snap := first.Project
	id := snap.Summary.Identifier
	items, err := d.planItems(ctx, snap, keys)
	if err != nil {
		return Started{}, err
	}
	var book settings.Runbook
	if d.o.PlanBook != nil {
		book, err = d.o.PlanBook(id)
	}
	if err != nil || len(book.Steps) == 0 {
		return Started{}, app.NotAllowed("%s has no Plan runbook. Set Plan with in the project settings.", id)
	}
	set := d.o.Settings.Now()
	root := SavedRoot(set, snap)
	if root == "" {
		return Started{}, app.NotAllowed("Choose an Orca workspace folder for %s first.", id)
	}
	name, title := "plan-"+strings.ToLower(keys[0]), "Plan · "+keys[0]
	if n := len(keys); n > 1 {
		name, title = name+"-"+strconv.Itoa(n), title+" +"+strconv.Itoa(n-1)
	}
	agent, err := d.planAgent(book, set.Projects.Runtime.Agent, snap, Vars{Name: name, Key: keys[0], Title: title})
	if err != nil {
		return Started{}, app.NotAllowed("%s", err)
	}
	startKey := "plan:" + strings.Join(keys, "+")
	tab := epicTab(items)
	if tab == nil {
		tab = &session.LaunchTab{Key: startKey, Title: title}
	}
	req := session.LaunchRequest{Repo: root, Name: keys[0], Title: title, Key: startKey, Tab: tab,
		Prompt: planPrompt(items, snap.Summary.Title, strings.TrimSpace(why))}
	agent.Apply(&req)
	s, err := d.open(ctx, d.Machine(), keys[0], req)
	switch {
	case err != nil:
		return Started{}, app.NotAllowed("The session did not start: %s", err)
	case s.Reused:
		return Started{}, app.NotAllowed("A Plan session for these items runs already. OverSire shows that session.")
	}
	d.planRows(ctx, who, keys, items, book, name)
	return s, nil
}

// planItems gives the items of keys in the project snap. It refuses an item of another project, and one with a live
// session on the sessions machine.
func (d *Desk) planItems(ctx context.Context, snap source.ProjectSnapshot, keys []string) ([]work.Item, error) {
	var live session.DaemonSessionsPage
	if err := d.Call(ctx, d.Machine(), methodGet, "/v1/sessions?schema=3", nil, &live); err != nil {
		return nil, app.NotAllowed("%s", err)
	}
	var items []work.Item
	for _, key := range keys {
		i := slices.IndexFunc(snap.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, key) })
		if i < 0 {
			return nil, app.NotAllowed("%s is not an item of the same project.", key)
		}
		if slices.ContainsFunc(live.Sessions, func(s session.DaemonSession) bool { return session.Live(s) && session.HasItem(s, key) }) {
			return nil, app.NotAllowed("%s has a live session. Stop it, or leave it out.", key)
		}
		items = append(items, work.Item{Project: snap, Item: snap.Items[i]})
	}
	return items, nil
}

// planAgent gives the agent of step 1 of book. An agent that does not exist runs standard, the default agent
// (OVERSIRE-1080).
func (d *Desk) planAgent(book settings.Runbook, standard string, snap source.ProjectSnapshot, v Vars) (session.AgentLaunch, error) {
	name := book.Steps[0].Agent
	if !strings.HasPrefix(name, "orca:") {
		if _, err := d.def(name); err != nil {
			name = standard
		}
	}
	return d.Agent(name, snap, v)
}

// planRows writes one row plan.started for each item. name is the name of the session.
func (d *Desk) planRows(ctx context.Context, who event.Actor, keys []string, items []work.Item, book settings.Runbook, name string) {
	summary := fmt.Sprintf("Plan session %s with %d item", name, len(keys))
	if len(keys) > 1 {
		summary += "s"
	}
	payload, _ := json.Marshal(map[string]any{"runbook": book.ID, "keys": keys, "step": book.Steps[0].ID}) // strings only
	for _, it := range items {
		d.o.Board.Wrote(ctx, who, "plan", &event.Draft{Kind: KindPlanStarted, Item: it.Item.Key, ParentItem: it.Subject().Parent,
			Project: strings.ToLower(it.Project.Summary.Identifier), Summary: summary, Payload: payload}, vendors.VendorRefresh{})
	}
}

// planKeys gives the keys in upper case, in their order, each one time.
func planKeys(keys []string) []string {
	var out []string
	for _, k := range keys {
		if k = strings.ToUpper(strings.TrimSpace(k)); k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// epicTab gives the tab of the one epic of all items, else nil.
func epicTab(items []work.Item) *session.LaunchTab {
	var tab *session.LaunchTab
	for _, it := range items {
		t := TabOf(it)
		if !strings.HasPrefix(t.Key, "epic:") || tab != nil && *tab != *t {
			return nil
		}
		tab = t
	}
	return tab
}

// planPrompt is the first message of a Plan session: the head, then the steps of each item.
func planPrompt(items []work.Item, project, why string) string {
	keys, list, steps := make([]string, len(items)), make([]string, len(items)), make([]string, len(items))
	for i, it := range items {
		keys[i] = it.Item.Key
		list[i] = "  " + it.Item.Key + ": " + it.Item.Title + " " + it.Item.URL
		steps[i] = strings.ReplaceAll(planSteps, "{key}", it.Item.Key)
	}
	if why != "" {
		why += " "
	}
	head := strings.NewReplacer("{keys}", and(keys), "{why}", why, "{project}", project, "{list}", strings.Join(list, "\n")).Replace(planHead)
	return head + "\n" + strings.Join(steps, "\n") + "\nStop when each plan is handed off. The review of each item comes back to this session. " +
		"Answer each comment, change the plan, and run the same command again.\n"
}

// and gives "A, B and C".
func and(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

const planHead = `Plan {keys} together, in this order. {why}Do not write code. Ask me when a decision is mine.
The items of {project}, in the order of the plan:
{list}
The items share decisions. Settle each decision once, for all the items.
Write one plan for each item to .oversire/plans/<KEY>.md, in this order. Start each part with a ## heading:
logic flow, files and interfaces, test plan, order.
For each item, in this order:`

const planSteps = `{key}:
  Replace the description of {key} with the refined details:
    oversire item edit {key} --body-file <file>
  Do not edit the OverSire block in the description.
  For a sizeable item, add sub-items in a sensible order, each with the same detail,
  and set the "blocked by" relations. Post the plan as a comment on {key}.
  Then hand off the plan for review:
    oversire review ready --key {key} --kind plan --plan .oversire/plans/{key}.md --note "<one line>"`
