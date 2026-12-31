# AGENTS.md

The web app of the daemon: Preact, `@preact/signals`, TypeScript and Vite. The rules of the stack are in the root `AGENTS.md`, "Browser UI and shim". Also read `../AGENTS.md`.

This file is the "Web kit": the contract for the page tickets. It gives the folder layout and each signature. When the code must differ, change this file in the same change.

Makers: [1192] = shell ticket OVERSIRE-1192. [1194] = design system ticket OVERSIRE-1194. Both merge before a page ticket starts.

## 1. Rules for a page ticket

- Change only `cli/web/src/pages/<area>/`. Change no shared file. Regenerated `src/api/wire/*.ts` is the one exception.
- A new shared part starts in your own folder. Do not import a different page folder. Use a slot (section 5) to share a page.
- One exception: `src/pages/work-kit/` has the item row, the item menu, the state menu, the dialogs, the reads, the queue rows and the marks of unsent changes. It has no route. Only the pages of that ticket import it, and the pages of OVERSIRE-1198.
- One more exception: `src/pages/pulls/` imports the fix dialog, the writes, the data hook, the status words and the `run-*` classes of `src/pages/runs/`. Both folders are pages of OVERSIRE-1196.
- No new npm package. Only `Markdown` sets `innerHTML`. No CDN. No remote image.
- Data comes from `/v1` only. Before 1193, run `npm run dev` with `OVERSIRE_DEV_DAEMON=<test daemon>` (the URL of a daemon that you start with its own `OVERSIRE_DAEMON_HOME` and port).
- A new `/v1` route has a command (CLI parity). A new wire type starts in `cli/contract`. Then run `go test ./web -run TestWireTypes -update` (section 9).
- Put pure logic in `.ts` files with `*.test.ts` (vitest, node environment). There is no DOM test library. Check the look and the keys in a browser.
- Each view works at 360 px, with the keyboard only, in light and in dark.

## 2. Folders

```
cli/web/
  embed.go  embed_test.go  types_test.go (generator)  dist/.gitkeep               [1192]
  index.html  package.json  package-lock.json  tsconfig.json  vite.config.ts  biome.json
  src/main.tsx
  src/api/     client.ts  blobs.ts  live.ts  resource.ts  wire/<schema>.ts (generated)   [1192]
  src/shell/   registry.ts  areas.ts  router.ts  title.ts  macTab.ts  keys.ts  prefs.ts  Shell.tsx  Sidebar.tsx  TabBar.tsx  Palette.tsx  Help.tsx  More.tsx  [1192]
  src/ui/      one file for each part (section 7)                              [1192, 1194]
  src/vendor/  markdown-it, highlight.js, Mermaid: third-party files. Do not edit  [1194]
  src/styles/  tokens.css  base.css  shell.css [1192]   parts.css [1192, then 1194]
  src/fonts/   Red Hat Text, Red Hat Mono (woff2)                              [1192]
  public/      icon.svg  licenses/ (fonts and vendored files; OFL.txt is /ui/licenses/OFL.txt)  [1192, 1194]
  src/pages/<area>/index.tsx   (+ the files of the area; CSS as `<area>.css`)
```

## 3. API client, `src/api/client.ts` [1192] (1193 adds the cookie and CSRF parts)

```
export class ApiError extends Error { readonly status: number; readonly body: unknown }  // 0 = no connection. message = body "error"
export type Query = Record<string, string | number | boolean | string[] | undefined>
export type CallOptions = { query?: Query; signal?: AbortSignal }
export function get<T>(path: `/v1/${string}`, o?: CallOptions): Promise<T>
export function send<T>(method: 'POST'|'PUT'|'PATCH'|'DELETE', path: `/v1/${string}`, body?: unknown, o?: CallOptions): Promise<T>
export function streamURL(path: `/v1/${string}`, query?: Query): string   // ws(s) URL, for /v1/sessions/{id}/stream
export function errorText(e: unknown): string
export function batch(calls: BatchCall[]): Promise<AppCallResult>   // item.batch: { as?, action, args }. It sends the rest itself
export function headers(more?: Record<string, string>, signal?: AbortSignal): Record<string, string>  // for a direct fetch
export const causes: WeakMap<AbortSignal, string>   // the trace of a load that a change caused. resource.ts fills it
export function newTrace(): void                    // a new action of the user
export const userTrace: () => string                // the trace of the last action
export type CallEnd = { call: string; status: number; trace: string; error?: string }  // call = "GET /v1/x", no query
export function onCallEnd(fn: (end: CallEnd) => void): void   // one listener, the reporter
```

- `send` always sets `Content-Type: application/json`. A 204 reply gives `undefined`.
- Each call sends `X-OverSire-CSRF: 1` and `traceparent`. A direct `fetch` uses `headers()` for the two.
- A 401 opens the `pair` page.
- An `AbortError` goes to the caller unchanged. Each other failure is an `ApiError`.
- `GET /v1/sessions` needs `query: {schema: 3}`.
- `src/api/blobs.ts` reads bytes: `blobURL(path): Promise<string>` (an object URL), `homeFile(url)` (the path of a file that the home keeps) and `pictures(images)` (the `image` of `Markdown`).
- Types: `import type { DaemonSession } from '../../api/wire/daemon'`.

## 4. Live data

`src/api/live.ts` [1192]: one socket, `GET /v1/stream`. It sends `ping` each 30 s. It connects again after 1 s to 30 s, and it continues after the last row that it has.

```
export function watch(topics: readonly Topic[], fn: (c: Change) => void): () => void
export function onReset(fn: () => void): () => void   // the daemon started again: all data can be old
export function onClient(type: 'notice' | 'noticeRemoved' | 'openRoute', fn: (m: FeedClient) => void): () => void
export function matches(topic: Topic, e: FeedEvent): boolean
export const connection: ReadonlySignal<'connecting' | 'open' | 'closed'>
export const version: ReadonlySignal<string | undefined>   // of the daemon
export type Change = { trace?: string; event?: FeedEvent }
export function onStep(fn: (text: string) => void): void   // each event and signal, for the reporter
```

A change is a hint. Read the data again with GET. Do not build state from a change. A `Topic` is the rows of the events table or a signal. A signal tells of data that changes with no row.

| Topic | Changes when | Data to read again |
| --- | --- | --- |
| `item/<KEY>` | a row of the item or of a sub-item | the item page, the epic page |
| `session/<id>`, `project/<KEY>`, `machine/<name>` | a row of it | plan and project lists |
| `kind/<kind>`, `kind/<domain>.*`, `kind/*` | a row of the kind (`contract/schema/event-kinds.json`) | the data of that domain |
| `state/sessions` | session summary, progress, a removed session, questions | sessions, needs you |
| `state/feed` | a vendor read | tracker items, epics, projects, pull requests, CI runs |
| `state/store` | a write of the home store | queue, plan, shared state, settings |
| `state/verify`, `state/findings`, `state/testmap` | a Verify run, a finding text, a test map | Verify runs, load, findings, test map |
| `state/runs`, `state/reviews`, `state/artifacts` | a run, a review, an artifact draft | the same |
| `state/group` | members, the lease, join requests | machines |
| `state/looks` | the look of a project | `GET /v1/project-looks` (`api/looks.ts`) |

`live.send` sends the `client` message. The daemon sends `notice` and `openRoute` to one client that sent it.

`src/api/resource.ts` [1192]: the only model for data that stays live.

```
export type Resource<T> = {
  data: ReadonlySignal<T | undefined>; error: ReadonlySignal<ApiError | undefined>; loading: ReadonlySignal<boolean>
  reload(): Promise<void>
  use(): () => void          // start; the result releases. For code outside a component (badges)
}
export type On = readonly Topic[]
export function resource<T>(key: string, load: (signal: AbortSignal) => Promise<T>, on: On): Resource<T>
export function useResource<T>(key: string, load: (signal: AbortSignal) => Promise<T>, on: On): Resource<T>
export function reloadLive(): Promise<void>   // loads each resource in use again ("Refresh now")
```

- The same `key` gives the same object. Thus Back shows the rows at once. Put each parameter in the key.
- It loads on first use, on a change of a topic and after a new start of the daemon. A load that failed also runs after a reconnect. One load runs at a time, plus one queued.
- A resource that no change makes old has `[]`.
- A failed reload keeps the old data and sets `error`.
- After a write, call `reload()`.
- Draw with `<Loaded of={r}>{(data) => ...}</Loaded>`. It shows the loading, error (with Retry) and stale states.

`src/api/report.ts`: the failures of a tab go to `POST /v1/web-reports`. `main.tsx` calls `reporter.start()`. It reports an error, a rejected promise, a preload that fails, a call with status 500 or more and a lost connection. A page does not call it. An `ApiError` is no error report, because `client.ts` tells of the call. A step and a report have no query and no text of the user. A failure that reaches the window also gives one toast for each different error. The build keeps the names of the functions, so a stack in the log names them.

`ui/Boundary.tsx` stops a throw at one part and shows the error card there. The shell has one at the route view, at the sidebar, at the bar, at the palette and at each nav badge (`small`). A page with a tab slot has one at its tab view. Put one around a new part that can stop on its own. The catalog section "Error card" shows it.

`notices.newVersion()` (`shell/notices.ts`) offers a reload one time, after a daemon update or when a file of the page does not load. A preload that fails gives no module: a caller of `import()` handles that.

## 5. Page registration, `src/shell/registry.ts` [1192]

Each `pages/<area>/index.tsx` has one export. The shell finds it with `import.meta.glob('../pages/*/index.tsx', {eager: true})`.

```
export const area: PageArea
type PageArea = {
  routes?: Route[]; tabs?: SlotTab[]
  nav?: NavEntry[] | ReadonlySignal<NavEntry[]>
  commands?: Command[]; sources?: PaletteSource[]
}
type RouteProps = { params: Record<string, string>; query: URLSearchParams }
type Route = { path: string; view: FunctionComponent<RouteProps>; nav?: string /* id of the current entry */
             ; bare?: boolean /* no sidebar and no bar */
             ; fills?: boolean /* ?full=1 hides the sidebar and the bar; the view stays mounted */ }
            | { path: string; redirect: string }
type NavEntry = { id: string; to: string; label: string; icon?: IconName; mark?: VNode; favorite?: boolean /* a star */
  menu?: MenuItem[]; section: 'main' | 'projects' | 'views' | 'foot'; order: number; badge?: ReadonlySignal<Badge | undefined> }
type Badge = { count: number; state?: StatusKind; label: string }        // label: "2 need you"
type Slot = 'work' | 'item' | 'epic' | 'project'
type SlotTab = { slot: Slot; id: string; label: string; order: number; view: FunctionComponent<RouteProps>
                 ; ownPane?: boolean /* the view draws its filter row and its own Pane */ }
type Command = { id: string; title: string; icon?: IconName; keys?: string; run(): void }
type PaletteSource = { group: string } & ({ items(signal: AbortSignal): Promise<PaletteItem[]> }   // read one time, filtered here
             | { find(query: string, signal: AbortSignal): Promise<PaletteItem[]> })      // 120 ms after the last key; its order stays
type PaletteItem = { id: string; title: string; key?: string; icon?: IconName; to: string; state?: string /* shows in the row */
             ; words?: string /* more searched text */ }
export function slotTabs(slot: Slot): SlotTab[]     // the owner of a slot draws these tabs
export function useKeys(commands: Command[]): void  // keys that work while a view is mounted; the palette shows these commands first, in the group "This page"
```

Give `useKeys` a stable array: a constant, or the result of `useMemo`.

Route patterns: `item/:key/:tab?`. A new path gives a new view. A new query does not. The pattern with more literal segments wins. Two equal patterns fail a test.

Command id `session.new` turns on the New session button of the sidebar and of More.

Nav `order`: main = Home 10, Work 20, Intake 30, Runs 40, Sessions 50, Pull requests 60, Artifacts 70, Insights 80. views = Activity 10, Failing runs 20, Unlinked runs 30. foot = Machines 10, Settings 20.

Phone bar (fixed by the shell): Home `''`, Work `work`, Runs `runs`, Review `work/review`, More `more`. An entry shows when its route or tab exists. More lists the other nav entries.

## 6. Router and focus, `src/shell/router.ts` [1192]

A URL is `/ui/<path>?<query>`. `<path>` uses the grammar of `RoutePath` in `contract/schema/link.json`. Do not invent a second path for a place.

```
export function navigate(to: string, o?: { replace?: boolean }): void   // to has no "/ui/"
export function href(to: string): string
export function setQuery(patch: Record<string, string | undefined>): void   // replaces the history entry
export function back(): void
export const current: ReadonlySignal<{ path: string; query: URLSearchParams }>
export function startRouter(view: () => ViewState, newTab?: (to: string) => boolean): () => void  // true: the page opens elsewhere
export function samePage(routes: { path: string }[], a: string, b: string): boolean  // same first segment and required parameters
```

`src/shell/title.ts`: `document.title` is `pageTitle(name, view) · OverSire`, for example "DCE: Map". `PageHead` sets the name (`name`, else `title`), and `NavTabs` sets the view: the label of each tab but the first. Thus each tab of the Mac window and each line of its Back list is different.

`src/shell/macTab.ts`: in the window of OverSire.app, it sends the view and the mark of the page to the tab, and it opens a new tab for a link of a pinned tab. In a browser it does nothing. `main.tsx` keeps `theme-color` equal to the ground color: the title bar takes it.

Put each tab, filter and selected row in the path or the query.
A saved preference of `shell/prefs.ts` has only what holds for each place, for example an order. At the open, a value of the URL wins.

| Paths | Area ticket |
| --- | --- |
| `''` (`home`, `inbox` redirect), `activity`, `work/:tab?` (`mine` redirects), `item/:key/:tab?`, `epic/:project/:id/:tab?`, `project/:key/:tab?/:sub?`. Owns the four slots | 1195 |
| `runs/:filter?`, `run/...`, `prs`, `pr/:org/:repo/:number` | 1196 |
| `sessions` (`agents` redirects), `session/:id`, `needs/:id`, tab `work/worktrees` | 1197 |
| `intake/...`, `groom`, `queue` and `plan` redirects, tabs `work/lanes`, `project/map`, `project/timeline`, `project/queue` | 1198 |
| tabs `work/review`, `item/changes`, route `work/review/:key` | 1199 |
| `insights/...` | 1200 |
| `settings/...`, tab `project/settings` | 1201 |
| `artifacts/...`, `artifacts/view/:id` (an artifact of this machine in a frame), tab `item/artifacts` | 1202 |
| `snap/...` | 1203 |
| `pair` / `catalog` | 1193 / 1194 |

Focus rules:

- A page with tabs or a filter row has the root `pg fix`. The head, the tabs and the row (`.tools`) stay, and a `Pane` scrolls. A phone (760 px or less) and a low window (520 px or less) scroll the sheet, and the tabs stay at the top. The settings keep their list of pages.
- `scrollBox()` in `ui/Pane.tsx` gives the element that scrolls now. Do not read the scroll of `.sheet`. In the tab `item/changes` it is the code (`.rv-body`): the files and the code scroll on their own, and `?full=1` (key `f`) shows only them.
- With the focus on the title or on the page, the arrows, Page Up, Page Down, Space, Home and End scroll it.
- On navigation the shell scrolls to the top, focuses the `h1`, sets `document.title` to "<title> · OverSire" and announces the title. So each view draws `PageHead` on the first paint, also while it loads.
- On Back the shell restores the scroll position and the element with the same `data-fid`.
- A live update never calls `focus()` and never changes the scroll. Key each list by a stable id. Do not replace data with a spinner.
- When the focused row goes away, `Rows` moves the focus to the next row, else to the `h1`.
- A live update does not close a dialog or a menu.
- A status that the user waits for goes to `announce(text)` (polite live region, `ui/announce.ts`).

Global keys [1192]: `Mod+k` and `/` search; `?` help; arrows move between rows. Back is the key of the browser. Areas add `n` (1197) and `g h`, `g w`, `g r`, `g i`, `g s`, `g p` as command `keys` of their "Go to" commands. A one-letter key does not run in a field, a dialog or a menu. Help lists each registered key.

In `keys`, a space splits two key specs ("Mod+k /"). `g` and one key is a sequence. No other key starts a sequence.

## 7. Shared parts, `src/ui/`

Common props (`class`, `data-fid`, native attributes) are not listed. CSS classes follow the preview (`.btn`, `.row`, `.st`, ...).

`StatusKind = 'run'|'you'|'pass'|'fail'|'warn'|'wait'|'queue'|'stop'|'idle'|'plan'`. `IconName` = the icons of the preview `kit.js` [1192].

[1192] parts:

| Part | Props |
| --- | --- |
| `Icon` | `name: IconName` |
| `Link` | `to` |
| `Button`, `LinkButton` | `kind?: 'default'\|'main'\|'ghost'\|'risk'`, `small?`, `icon?`, children; `LinkButton` has `to` |
| `IconButton` | `icon`, `label` (name and tooltip), `small?` |
| `Status` | `state: StatusKind`, children = the word |
| `StatusGlyph` | `state`, `label` (needed when no word is near) |
| `Kbd` | children |
| `PageHead` | `title`, `name?` (of the tab, else `title`), `mark?` (below the title), `answer?`, `actions?`, `crumb?: {to, label}[]` |
| `Loaded` | `of: Resource<T>`, `empty?: (data) => string \| undefined`, `children: (data) => VNode` |
| `Dialog` | `title`, `onClose()`, `width?`, children. Native `<dialog>`, focus goes back to the opener |
| `ask(o)` | `{title, body, yes, risk?}` gives `Promise<boolean>` |
| `toast(o)` | `{title, body?, state?, actions?: {label, run}[]}`; 3 at most |
| `announce(text)` | polite live region |
| `Boundary` | `part` (the name in the report), `small?` (a badge), `page?` (the card has the frame of a page), children |
| `StaleNote` | `onRead()`: the ticket changed under the text that the user holds |
| `FileLink` | `name`, `url` of a file. A file of the home is a button that saves the bytes. Each other file is a link |

`OpenIn` [1203]: `target: {key | session | artifact | logs, file?}`. It shows "Show in Finder" and "Open in Terminal" when `session.local` is true.

[1194] parts:

| Part | Props |
| --- | --- |
| `Section` | `title`, `mark?` (next to the title), `count?`, `end?`, children |
| `Pane`, `TabView` | `Pane: keys? (the keys of its aligned lists), class?`, children (the scroll box of a `pg fix` page). `TabView: tab: SlotTab, params, query` draws a tab in a `Pane`, or alone with `ownPane` |
| `Rows`, `Row` | `Rows: label, cols? (a `Cols` of `ui/columns.ts`)`; `Row: id, to, title, state?, k? (key), sub?, actions?, showActions?, end?, selected?, onSelect?(checked)`. With `cols` the columns of the rows are equal: `lead?, ticket?, cells?` too, a prop that is given keeps its column, and `end` is after the title. The cell that a phone shows has the class `fact`. A list with its own `li` (activity, worktrees, settings) keeps the same order of parts. A key is never cut: `--k` is only the minimum width of the key column |
| `NavTabs` | `label`, `tabs: {to, label, count?, state?}[]` (link tabs, `aria-current`; the arrows move the focus, Enter opens) |
| `Table` | `label, columns: ({id, label, width?, num?, sortable?, look?, cell(row)})[], rows, rowKey, sort?, onSort?, class?`. A real table with a header that stays. A sortable header is a button. The name column has `look: 'main'`, and its `.lk` with `data-fid` covers the row. `stat` and `acts` headers have no text on screen. A phone shows the facts below the name |
| `Menu` | `trigger` (a button), `items: ({label, icon?, keys?, disabled?, risk?, run} \| 'separator')[]`; `openMenu(anchor, items)` for a row or a point. A `Menu` in a `Row` or a table row also opens on a right click and on the menu key |
| `Field` | `label`, `error?`, `hint?`, children (links `aria-describedby`) |
| `TextInput`, `TextArea`, `Select` | native attributes; `Select: options: {value, label}[]` |
| `Checkbox`, `Switch` | `label`, `checked`, `onChange`; `Switch: count?` (after the label) |
| `Segmented`, `Chips`, `Options` | `label`, `options: {value, label, hint?}[]`, `value`, `onChange` (`Options` = radio cards; `Chips` has `value: string[]`) |
| `Tag`, `Count`, `Avatar`, `ProjectMark` | children; `Avatar: name`; `ProjectMark: name, hue (a CSS color), image?, emoji?` |
| `Box`, `Facts` | `Facts: items: {term, value}[]` |
| `Bar` | `label`, `parts: {percent, state?}[]` (meter; text in `label`) |
| `Slots` | `used`, `total`, `label` |
| `Lane` | `label`, `spans: {from, to, kind: 'work'\|'wait'\|'other'}[]`, `from`, `to`, `ended?` |
| `Charts` | `Columns: label, series, days, format, marks` (stacked columns), `Legend: series`, `useMarks(values)` (the marks of a chart are one Tab stop, with a tooltip), `useWidth`, `StackedBars`, `DayBars`, `HourCells`, `HBars`, `Spark`, `Table`. A `series` is `{name, color, pattern}`. The colors of the series are `--s0` to `--s5` |
| `Strip` | `label`, `lanes: {id, label}[]`, `blocks: {id, lane, start, end?, usualEnd?, state, label}[]`, `marks?: {at, label}[]`, `range: {from, to} \| 'live'`, `selected?`, `onSelect?(id)`, `onOpen?(id)`; pure `layoutStrip()` in `ui/stripLayout.ts` |
| `LogView` | `label`, `lines: {id, time?, text, kind?: 'cmd'\|'ok'\|'err'\|'ask'\|'note', unit?}[]`, `live?`, `unit?`, `onClearUnit?` (has search, Errors only `e`, Follow `f`, copy) |
| `Markdown` | `text`, `image?: (src) => Promise<string \| undefined>` (a blob URL; with no function a picture is a link) (markdown-it, highlight.js, Mermaid: the files of `src/vendor/`, loaded on first use; raw HTML off; a remote image shows as a link). `loadHighlighter()` gives the same highlight.js to a page that draws code: it makes text nodes, not HTML |

Times are epoch milliseconds. `STATE_WORDS` in `ui/StatusGlyph.tsx` gives the word of a state.

The page `catalog` (palette: "Parts catalog") shows each part in light and in dark. Add a new shared part to it.

`theme` in `shell/prefs.ts`: signal `'system'|'dark'|'light'|''` (`''` = system), kept in the browser. `firstPage`: the route that a new tab opens (`''` = Home). Settings (1201) changes them.

`ui/roving.ts` [1192]: `listKeys(e, items)` moves the focus with the arrows, Home and End. `menuKeys(e)` does it for the items of a menu, `tabListKeys(e)` for tabs. `nextBlock` moves in a `Strip`. `useKeptFocus` keeps the focus when a row or a block goes away. `ui/Menu.tsx` [1192] has `openMenu(anchor, items)`.

Preact 11 adds no `px` to a number in `style`. Write the unit.

Not shared: map, project timeline (1198), project board (1195), diff and code lines (1199), xterm terminal (1197), artifact frame (1202), snap editor (1203). Code and files open in Arbor.

## 8. Copy from arbor/web (keep the names; fix both copies)

| From | To | Ticket |
| --- | --- | --- |
| `embed.go`, `.gitignore` lines, goreleaser `before` hook | `cli/web`, `cli/.goreleaser.yaml` | 1192 |
| `package.json` scripts, `tsconfig.json`, `biome.json`, `vite.config.ts` | `cli/web` | 1192 |
| `src/api/client.ts` (`ApiError`, reconnect backoff) | `api/client.ts`, `api/live.ts` | 1192 |
| `src/commands/commands.ts` (`keySpecs`, `matchKeys`, `formatKeys`, `rank`, `isEditable`) | `shell/keys.ts` | 1192 |
| `src/workbench/Palette.tsx`, `paletteModel.ts` (pattern) | `shell/Palette.tsx` | 1192 |
| `src/workbench/roving.ts` (`menuKeys`; `tabListKeys`) | `ui/roving.ts` | 1192; 1194 |
| `src/workbench/layout.ts` (`visibleRange`) | `ui/layout.ts`, for long logs | 1194 |

## Browser access (from OVERSIRE-1193, added after the first version)

- `src/api/session.ts` gives `session` (signal of `WebSession` of `api/wire/web.ts`: `local`, `access`, `home`, `name`) and `canWrite` (signal, full access). OVERSIRE-1193 makes the file.
- Hide or disable each write control when `canWrite` is false. "Read and answer" can only answer questions and permission prompts. The server also refuses the write.
- When `session.local` is false, a control for a "home machine only" route shows the text "Do this on the home machine". The list is in the spec of OVERSIRE-1193, "What a browser can call".
- Do not use `<img src="/v1/...">`, `<a href="/v1/...">` or a form to `/v1`. These send no CSRF header and get 403. Read the blob with the client and use an object URL.
- A `GET` route changes nothing and gives no secret value.
- On plain HTTP (a remote browser with no HTTPS) these do not work: notices, `getDisplayMedia`, `navigator.clipboard`, `crypto.subtle`, service workers. A copy button needs the fallback of the kit: select the text and `document.execCommand('copy')`.
- A page never starts a write from its URL. A dialog URL opens the dialog with values. The user starts the write.
- Page tickets are blocked by 1192, 1193 and 1194.
- `OnMember` (`cli/internal/server/member.go`, 1193) is the only way from the home to a member for a page. A route takes `?machine=<name>`.
- The heads `pr`, `session`, `needs`, `groom`, `snap` are in `link.json` from 1192. No page ticket changes that file.
- Permitted changes outside the own folder: 1201 adds `src/api/looks.ts`; 1203 adds `src/shell/notices.ts`, `src/ui/OpenIn.tsx` and `send` of `src/api/live.ts`; 1203 handles the message `openRoute`.
- Reads of the action catalog use `GET /v1/actions/{id}?args=<JSON>` (OVERSIRE-1193). Writes use `POST /v1/actions/{id}`.
- Area added by OVERSIRE-1203: `snap/...` (folder `pages/snap/`). 1203 also makes `src/ui/OpenIn.tsx` and `src/shell/notices.ts`.

## 9. Build and test

- Run the checks through Verify: `oversire verify -- sh -c 'cd web && npm ci && npm run lint && npm test && npm run build'`. `npm run fmt` formats the files.
- Make the wire types again after a contract change. A Verify run can use a different machine, and it sends no file back. Get the files through the output:

```bash
oversire verify -- sh -c 'go test ./web -run TestWireTypes -update && echo WIRE-BEGIN && tar -cz -C web/src/api wire | base64 && echo WIRE-END' \
  | sed -n '/^WIRE-BEGIN$/,/^WIRE-END$/p' | sed '1d;$d' | base64 -d | tar -xz -C web/src/api
```
