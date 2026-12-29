# Automations

The daemon of the home runs the automatic actions. The web UI and the CLI show the results. Thus two machines do not start the same agent, write the same Plane comment or pay for the same AI job (OVERSIRE-319, OVERSIRE-1023, OVERSIRE-1252).

## What is an automatic action

- **Autopilot** of each project, and **Pause all**. See [autopilot.md](autopilot.md).
- **Enhance vague items**: the auto start of Enhance on a new intake item. The home daemon does it.
- **Cleanup**: the automatic removal of what a finished item left behind. See [Cleanup](#cleanup).
- **Plane write-back** (project settings, `/ui/project/<KEY>/settings`): the links to pull requests and runs, the `session:*` label, the OverSire block in the item text, the move to review and the session summary comment. The home daemon does it. At the first write for an item, it reads the links, the labels and the block that are there.
- **Worktree binds**: the home daemon binds a new worktree to its item when the guess is sure.
- **Parent guard**: a Done parent with open sub-items goes back to its last open state, with one comment (`/ui/settings/general`). The home daemon does this one time for each close. If you close the parent again, it stays Done. Only a close of the last 7 days counts.
- **Epic auto-close**: an open epic with all its items done goes to Done (project settings, on by default). The home daemon does this one time for each change to "all items done". If you reopen the epic, it stays open until an item opens. An epic with no items never closes. The first run closes each epic that is ready to close. The next poll writes `epic.closed` with the actor `epic-auto-close`. The daemon closes an epic only when it has the list of all items of the project, and neither the list nor the counts of the tracker have an open item.
- **Epic reopen** (the same setting): a done epic becomes active when an item of it opens, or when an open item comes into it. The daemon writes `epic.updated` with the actor `epic-auto-close` and the reason `item-opened`. A canceled epic stays canceled. The first time that the daemon sees a done epic, it records its open items and changes nothing. Thus an epic that you close with open items stays closed until one of them closes and opens again, or a new open item comes in.
- **Flaky re-run**: a new failure of a flaky workflow gets one run of its failed jobs (`/ui/settings/ai`). The home daemon does it. OverSire sends no alert for this failure. The next failure gives the alert.
- **AI jobs**: the CI failure reason, the CI digest and the session status. The daemon of the home runs them.

An action that you start with a click is never an automatic action.

## Cleanup

With **Clean up automatically** on (off by default), the home daemon looks each minute. It removes the safe lines of each item that is finished for the wait time. It reads each folder again directly before it removes it. It removes only on its own machine.

| State of the folder | Result |
| --- | --- |
| Clean, merged, no agent | Goes away |
| A changed or a new file | Stays |
| A commit that is not in the base branch | Stays |
| An agent is open in the folder | Stays |
| A second item uses the same folder and is not finished | Stays |
| OverSire cannot read the state | Stays |

Git does not refuse to remove a folder with ignored files. An ignored file, for example `.env` or a local database, goes away with its worktree.

A worktree group also stays when it has a file that OverSire does not know. By hand, `oversire worktree rm KEY` leaves out the groups. Name the line of a group with `--line` to remove it.

Each removed worktree gives one `worktree.removed` row. The actor of an automatic removal is `cleanup`. The Activity page shows the rows.

## The home

The daemon of the home (the HOME chip on `/ui/settings/machines`) holds the lease `automations`, also when the group has a cloud.

1. The daemon takes the lease after it has the state of the automatic work.
2. A home that never had an app of an old version takes the lease at once.
3. A home that did not get the state from its old app waits. It makes the notice "Automations are off": run `oversire group take-state`.
4. To move the automations, make another machine the home.

The daemon routes are in the [README](../README.md), sections "Leases" and "Automations".

## Memory

Each job of the daemon keeps what it did in `<data>/core.db` (kind `flow.jobs`): `guard` (parent guard), `epics` (epic auto-close), `flaky` (flaky re-run), `writeback` (write-back and session summary), `held` and `pilot` (autopilot). A job writes its memory before it writes to the tracker. Thus a restart does not make a second write.

A new home copies the memory of the old home.

A job uses only the data that the daemon read after its start. Before the first read of the tracker, it writes nothing.

## The roles of a machine

Each machine of the group has one role. `/ui/settings/machines` shows it as a chip.

| Chip | Machine |
|---|---|
| HOME | The home of the group (`group.home`). Its daemon keeps the store and the lease, and runs the automations. |
| WORKER | Another member of the group. |
| CLIENT | A machine with a paired device (a CLI or a shim) and no member daemon. Its devices get their data from the home. |

**Make home** in the menu of a machine moves the store and the automations. `oversire group home <machine>` does the same. `oversire group show` tells who runs the automations: "automations: mbp".

## Recover the home

Only the home can change the home. When the home machine is lost for good (a dead disk, a stolen Mac), no machine can take its place. Run one command on a WORKER:

```
oversire group recover-home --from <machine>
```

The command makes that machine the home, but only when two conditions are true:

1. The old home does not answer `GET /v1/whoami` on any of its addresses.
2. Its `lastSeen` in the roster is 15 min ago or more. `--force` goes past this condition.

A Windows machine cannot be the home. Thus it refuses `recover-home`, and it refuses a move with `oversire group home`.

The command prints the old home and asks you to type its name. `--yes` asks nothing and needs `--from`. The web UI has no button for a recovery, because a recovery is rare and can harm data. A recovery writes one `group.home_recovered` row.

When the old home comes back, its pull of the roster moves the home away from it: it is a WORKER now. The roster has `homeEpoch`, which goes up at each change of the home. A merge takes `home` from the side with the higher `homeEpoch`. Thus the old home cannot set its stale `home` again, also when it raised its own `version` while it was away.

## Shared results

The owner writes the AI results to the synced store, collection `ai-outputs` (`AIOutput` in `contract/schema/store.json`). There is one record for each kind and subject:

| Kind | Subject | Body |
|---|---|---|
| `ci-explanation` | the run | the failure reason |
| `ci-digest` | `today` | the digest of the day |
| `session-status` | the item key | the status of its session |
| `ci-flaky` | the repo and the workflow (`repo\|workflow`) | empty; `at` is the last flaky run |

The web UI reads the records. When the hash of the text agrees, the daemon makes no AI call.

## Start keys

The queue and the ▶ start send the start key `work:<KEY>`. Enhance sends `enhance:<KEY>`. Refine on an intake item sends `refine:<KEY>`. The daemon keeps at most one live session for each key. Thus two starts of one item get one session.
