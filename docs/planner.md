# The Planner

The Planner orders the queue lanes. Two items that change the same code area then do not run at the same time. The Planner is paid: it needs OverSire Cloud. The queue lanes, the area tags and the queue gate work without the cloud.

## Terms

- **Area.** A named part of the code, for example `contract` or `queue-page`. An item has up to 6 areas (`ItemAreas.maxAreas`).
- **Kind.** Each area is `core` or `feature`. A core area is always serial. A feature area is serial, or two items can share it (`PlannerSettings.sharedFeature`). An unknown kind acts as core.
- **Catalog.** The areas of a project (`AreaCatalog`), with glob rules that map paths to areas. User rules win, then learned rules, then graph rules. A proposed area does not match a path before you accept it.
- **Claim.** The areas of a running item (`AreaClaim`). The hub writes it. Changed paths grow the claim. When another item holds the area, the claim is blocked and the next work order of the item waits.
- **Overlap count.** For each pair of items in the same column: 3 for a shared core area, 1 for a shared feature area. Only Now and Next count.

## Glob rules

- `*` matches in one part of a path.
- `**/` matches any number of parts.
- `?` matches one character.

## The queue

The web UI shows each lane on **Work › Queues** (`/ui/work`) and on the Queue tab of a project (`/ui/project/<KEY>/queue`). The Queue tab has these lists:

- **Now**: the items that run.
- **Next**: the items with no hold, in start order.
- **Waiting**: the items with a hold, with the reason, for example an open blocker or a busy area.

A start of autopilot does not go through the order gate of the cloud. It obeys the blockers and the busy areas of the map. `oversire queue` shows the lanes.

## The plan change

The Planner writes one open suggestion for each lane, with a `plan` proposal (`PlanDraft`):

- `order`: move an item after another item, or to the start (`after` is null).
- `relations`: add or remove a `blockedBy`, `blocks` or `relatesTo` relation in the tracker.
- `areas`: add or remove an area on an item.

Each line has a reason. Review the change in **Plan changes** on the Queue tab, or with `oversire plan ls`. Clear a line to keep it out, or use `oversire plan accept ID --drop N`. `SuggestionEdit.drop` names the lines by index: first the order lines, then the relations lines, then the areas lines. The hub then writes the areas, the lane order and the relations, in that sequence.

The hub checks each line before it writes the suggestion. It drops a line that makes a cycle, names an unknown item, or moves a running item. It also drops an order line that makes the overlap count higher. It does not check the overlap count for the areas lines. Thus the review text can say that the change lowers, raises or keeps the overlaps.

## Triggers

`PlannerSettings.mode`:

- `off`: no runs.
- `hourly`: at most one run each hour. A held item gets a run at once.
- `live`: a run on each trigger (item created, done or reopened, a queue change, a PR merged, a CI failure).

## Signals from the home

The home daemon collects two signals when it has a cloud account with the Planner. It writes them to the home store, and the state sync sends them to the cloud. Only paths leave the machine, never file text.

- **Changed paths** (`ChangedPaths`). Every 120 s, for each session of the home that starts, works or waits and has an item: the files that each checkout of its folder (or of the worktree group of the item) changed since it left the HEAD of the main checkout, plus the untracked files. The daemon writes a list only when it changed. The runner sends the same data as a `paths` message for its own work orders.
- **Area candidates** (`AreaCandidates`). Once a day, for each project with a local folder: the import graph of the Swift, Go and TS/JS files. Hubs are the top 5% of the nodes by importers. Clusters are groups of files that import each other. The hub turns them into proposed areas. `oversire area scan [PROJECT]` and **Scan imports** on `/ui/settings/runbooks` read them at once.

## Settings

The settings of the Planner (`PlannerSettings`) are a record of the home, for each project. A project with no record has the mode `hourly` and feature areas one at a time. No page changes the mode or the areas of the catalog. The slot count of the record is the slot count of the queue (`/ui/settings/runbooks`). The default is 3.
