package contract

// The head of each schema file that the Go types make. TestSchemas reads it.

// One connected vendor account. Secrets are never in this object, only the names of their Keychain or vault keys.
// The $defs hold the OverSire Cloud account and device pairing.
//
//contract:file account 1 AccountConfig

// Typed writes that the app or the cloud sends to an adapter.
//
//contract:file actions 2 OverSire actions

// The plan limits of the agent accounts of the group. An agent account is one vendor login of a harness. Each
// daemon reads the accounts of its machine logins and live sessions, and sends them to home (POST
// /v1/agent-accounts/report, daemon credential). Home merges them by id, keeps the levels and the acknowledge
// records, and writes the limits.* events. The app and the CLI read GET /v1/agent-accounts on home (refresh=1
// reads again first). Acknowledge: POST /v1/agent-accounts/ack. Levels: PUT /v1/agent-accounts/levels. Not
// account.json: that file holds the tracker and code host accounts.
//
//contract:file agent-account 1 OverSire agent accounts

// The time spans of the agent sessions. Each daemon makes one AgentSpan row for each span of the sessions of its
// machine. A member daemon sends its new rows to home (POST /v1/spans/rows, AgentSpanAppend). Home keeps all rows
// and answers GET /v1/items/{key}/time (AgentTimePage) and GET /v1/items/{key}/spans (AgentSpanPage). A row is not
// an event row: it stays in the group. No row goes to the cloud or to the AI recap. A row holds no arguments and
// no prompt text. Each time has milliseconds.
//
//contract:file agent-span 1 OverSire agent spans

// The agents of OverSire as the daemon and the CLI show them. An agent (store.json AgentDef) is a defined account
// (store.json AgentAccountDef) plus a model, an effort, a mode and flags. Home holds the records. GET /v1/agents
// gives AgentList, GET /v1/agents/{name} gives AgentView. These routes also answer the commands oversire agent ls,
// show and test. Not GET /v1/agents/{harness}/models (daemon.json AgentModels).
//
//contract:file agents 1 OverSire agents

// The model endpoints of the cloud and the route of each AI task kind. A route change needs only config. Prices
// are integers in micro-USD for each million tokens.
//
//contract:file ai-endpoint 1 OverSire AI endpoints and routes

// A unit of AI work. An API key engine, AgentBinder or cloud credits can run it.
//
//contract:file ai-task 1 AITask

// Cloud alerts (paid): the cloud sends one alert when an agent waits for the user longer than the delay. The app
// reads and changes the settings and the channels (GET /v1/alerts, PUT /v1/alerts/settings, the channel routes).
// The home daemon reports the open waits of the group (POST /v1/alerts/report, device role reporter). The cloud
// keeps the timer and the history (7 days). A wait id is the id of the wait.started row.
//
//contract:file alerts 1 OverSire cloud alerts

// The actions of the daemon (OVERSIRE-1252). POST /v1/actions/{id} runs one entry of the table of actions with an
// ActionRequest and answers with an AppCallResult. GET /v1/actions gives an ActionsPage. A machine that is not
// home sends the action of its own CLI to POST /v1/actions/{id} on the home daemon, with its daemon credential and
// the headers X-OverSire-Forwarded and X-OverSire-Via cli@<machine> (OVERSIRE-1027). The daemon advertises the
// feature actions.
//
//contract:file app-call 4 OverSire actions

// Auto-approve and Keep going. Auto-approve answers a tool permission prompt for the user when a preset rule
// matches and no always-ask group matches. Keep going answers a simple go on question at the end of a turn after a
// delay. The home daemon keeps the settings. Routes: GET and PUT /v1/approvals/settings, GET
// /v1/approvals/activity, POST /v1/questions/{id}/hold, PUT /v1/sessions/{id}/keep-going. The plan of a question
// is DaemonQuestion.keepGoing and the counts of a session are DaemonSession.auto (daemon.json). Feature names:
// approvals and keep-going. The events are approval.allowed, approval.held, keepgoing.answered and
// keepgoing.skipped (event-kinds.json).
//
//contract:file approvals 1 OverSire approvals and Keep going

// The Arbor hub of a machine and the setting of its keeper (OVERSIRE-1062). The answer of GET /v1/arbor, PUT
// /v1/arbor/settings and POST /v1/arbor/sync, and the arbor block of GET /v1/whoami.
//
//contract:file arbor 1 OverSire Arbor

// The artifacts that a daemon keeps: bundles that an agent publishes to This Mac or to a Claude account
// (OVERSIRE-686). An artifact has its own id; the tickets are optional links. oversire artifact put <dir> stores a
// new version, and an agent or a person can save an artifact with a name and no ticket. Names are unique on each
// daemon. GET /v1/artifacts lists the rows, newest first; GET /v1/artifacts/{id} gives the detail; POST
// /v1/artifacts/{id}/publish publishes the latest version again. This Mac serves the pages through the
// trebi-artifacts library: /a/{cap}/, /_t/ and /h/{cap}/ are Public, and the unguessable cap guards each page, and
// a cap expires. /artifacts/{token} serves the host page of the newest state, and /artifacts/{token}/v/<n> the
// host page of one version. The stable link shows the newest state and changes in place. /artifacts/{token}/live
// goes to the stable link. Each request makes a new cap of 12 h, so these stable links do not expire. For This
// Mac, the daemon gives only stable links. To a Claude account, the daemon holds no token: put answers the MCP
// call that the agent of a Claude session makes (publish_with_mcp), and the agent reports the slug with POST
// /v1/artifacts/{id}/link (OVERSIRE-687). A move publishes the latest version of each artifact of a project, or of
// one artifact, to a new target (ArtifactMove, OVERSIRE-693). A pull brings a Tier A claude.ai page into a ticket:
// the agent reads it with the MCP, saves the files, and pull stores them as a new version (ArtifactPull).
//
//contract:file artifact 3 OverSire artifacts

// Cloud AI credits. Money is an integer in micro-USD (1 USD = 1000000). Dates are ISO 8601 UTC. The hub writes
// these records. Clients only read them.
//
//contract:file billing 1 OverSire billing

// The CI data for the agents (OVERSIRE-542). The home daemon writes the `ciJobs`, `ciChecks`, `ciState` and
// `ciHistory` docs and the `runs` doc into the mirror feed (mirror.json). It reads these bodies and answers GET
// /v1/ci with the answer types below. The daemon advertises the features mirror-ci and ci in DaemonInfo.features.
// Times are ISO 8601 text. The types marked P2 and P3 belong to later phases of the CI ops epic.
//
//contract:file ci 2 OverSire CI ops

// GET /v1/ci/stats on the home daemon (OVERSIRE-639). The daemon computes the stats from the CI history of the
// Book. Minutes are run-minutes: the sum of the job times, else the wall time of the run.
//
//contract:file ci-stats 1 OverSire CI stats

// A run is one scope of work on one integration branch: an epic or a parent item, with one worker for each leaf
// ticket. A conductor session drives the run with the oversire conduct commands. The home daemon keeps the record
// (/v1/runs). The run branch is epic-<short id> or <key in lower case>, from main. Each worker has its own branch
// from the run branch. Nothing is pushed. Dates are ISO 8601 UTC.
//
//contract:file conduct 1 OverSire conductor runs

// The HTTP API of the oversire daemon on a machine, and the group of the machines of one user. Events use
// provider-event.json (kind session), the home store uses store.json and work orders use work-order.json.
//
//contract:file daemon 4 OverSire daemon

// One row of the events table (OVERSIRE-377). Each change in the work makes one row: agent sessions, turns, waits,
// your prompts and decisions, git, CI, provider activity, automation. The home daemon holds the full table. Each
// other daemon keeps a local copy and sends its rows to the home. The kinds are in event-kinds.json. Routes: POST
// /v1/events, POST /v1/events/links, GET /v1/items/{key}/events, GET /v1/events/rows. The live tail is the frame
// {type: event} on the WebSocket of the daemon. The SQL columns use snake_case (seen_at, parent_item, actor_type,
// on_behalf). Dates are ISO 8601 UTC.
//
//contract:file event 1 OverSire events

// The result of a Groom session (OVERSIRE-336): the JSON object in the oversire-result block of its last message.
// The agent proposes a cleanup of the open items of one project. The daemon writes only the lines that the user
// selects. GroomReview is the record that the daemon keeps of one run.
//
//contract:file groom 1 OverSire Groom

// The data of the pages of intake and Enhance (OVERSIRE-1315): the data of the actions intake.list and
// enhance.show. EnhanceResult is the JSON object in the oversire-result block of the last message of an Enhance
// session.
//
//contract:file intake 1 OverSire intake

// AI jobs that the cloud hub runs for an account. A job only writes suggestions. Dates are ISO 8601 UTC.
//
//contract:file jobs 2 OverSire jobs

// Links that open a page of the web UI on the Mac of the click (OVERSIRE-593). GET /go/<RoutePath>?focus=<Focus>
// on a daemon (Public) finds the Mac of the click from the remote address, sends OpenRouteFrame to a client of
// that Mac that opens links: the shim on /v1/connect, or a page on /v1/stream, and answers with a small HTML page.
// When the Mac of the click is not known, the daemon picks the client with the latest user input. POST /v1/open
// (loopback) does the same push for the command oversire open. The daemon advertises the feature links in
// DaemonInfo.features, and the base of the web links in DaemonInfo.listen.web.
//
//contract:file link 2 OverSire links

// The log of the daemon (GET and DELETE /v1/logs, PUT /v1/logs/settings, GET /v1/traces/{trace}). No line holds a
// secret.
//
//contract:file logs 1 OverSire daemon log

// Short, editable facts that AI jobs read. The user edits them. An entry that the AI proposes is a suggestion
// first.
//
//contract:file memory 1 OverSire memory

// The mirror feed of the home daemon (OVERSIRE-525). The home daemon writes the provider data in the feed. Each
// client reads it with a cursor. The daemon reads only the bodies named in MirrorDoc.body. Routes: GET /v1/mirror
// (MirrorHead), GET /v1/mirror/docs (MirrorPage), GET /v1/mirror/index (MirrorIndex, apps only). All routes are on
// the home daemon, also when the group has a cloud. A daemon that is not home answers 409 with error and home. The
// daemon advertises the feature mirror in DaemonInfo.features. Without `with=ci`, the answer of the page and index
// routes leaves out the docs of the kinds `ciJobs`, `ciChecks`, `ciState` and `ciHistory`. An app that does not
// know these kinds thus works. The head `seq` values stay the same, so a page can have gaps in `seq`. The daemon
// advertises the feature mirror-ci for these kinds (ci.json). It advertises the feature ci-history for
// `ciHistory`.
//
//contract:file mirror 2 OverSire mirror feed

// The notices of the home daemon (OVERSIRE-1323). The shim on GET /v1/connect and a page on GET /v1/stream send
// ClientState at the connect, on a change and each 30 s. The daemon sends each notice to one client: a shim before
// a page, then the smallest idle time. Only daemon code gives a label, a method or a path of a button. The shim
// posts only a path that starts with /v1/ on the home daemon.
//
//contract:file notice 1 OverSire notices

// The body of POST /v1/open-in (OVERSIRE-1323): show a folder of the daemon in the file manager or in a terminal
// of this machine. Only a caller on loopback. Exactly one of key, session, artifact and logs names the folder.
//
//contract:file open-in 1 OverSire open in a program

// The pace of the agent accounts of the group. The home daemon compares the use of each plan limit window
// (agent-account.json) with a pace line: the part of the window that automatic work may use by now, after it keeps
// a reserve for the user. line = (100 − reserve) × time gone ÷ window length. The worst window sets the state of
// the account. The settings are on home only, in pace.json of the config folder. Routes: GET /v1/pace[?account=],
// PUT /v1/pace/settings. The events are pace.changed and pace.held (event-kinds.json). The limit data stays in
// agent-account.json.
//
//contract:file pace 1 OverSire pace

// The data of the reads that the web pages of the plan and the queues use (OVERSIRE-1314).
//
//contract:file plan 1 OverSire plan pages

// The rows of the menu bar popover: GET /v1/popover (OVERSIRE-1323). The buttons of a row are the buttons of a
// notice, and POST /v1/notices/{id}/press runs them.
//
//contract:file popover 1 OverSire popover

// The prices of the agent accounts as the home daemon shows them. The records are in store.json: RateCard and
// RateRow (collection rate-cards) and AccountPricing (collection agent-prices). The home daemon calculates the
// cost in one place and never stores it. GET /v1/prices gives PricesPage. GET /v1/usage with cost=1 adds UsageCost
// (token-usage.json). The app reads these views, not the collections. USD only. Money has at most 6 decimals.
//
//contract:file prices 1 OverSire prices

// What does not work now (GET /v1/problems). A problem closes when the state is good again.
//
//contract:file problem 1 OverSire problems

// How a project shows (GET /v1/project-looks), and the settings of a project at its tracker.
//
//contract:file project-look 1 OverSire project look

// A hint that a subject changed. The app gets the full data from the adapter.
//
//contract:file provider-event 1 ProviderEvent

// IDs and refs that name a thing at a vendor.
//
//contract:file refs 1 OverSire refs

// The review gate (OVERSIRE-365). An agent ends a task with commits in its worktree group .wt/<key>, or with a
// plan. The daemon of the session machine finds each review, computes the diffs, keeps the pending comments and
// the rounds, sends a submitted batch to the session, and merges locally. It never pushes. Routes: /v1/reviews.
// GET /v1/reviews?merged=1 adds the merged reviews. POST /v1/reviews/backfill (loopback only) finds the landed
// range of old merges. Dates are ISO 8601 UTC.
//
//contract:file review 1 OverSire reviews

// A runbook takes one item from plan to merge in a fixed list of steps. Each step is a fresh agent session. The
// daemon of the sessions machine runs the steps in order (/v1/runbook-runs). The app keeps the runbooks in
// config.json. Dates are ISO 8601 UTC.
//
//contract:file runbook 1 OverSire runbooks

// The messages on the WebSocket between the hub and a runner device (role runner). Each message is one JSON text
// frame. A side ignores a message type that it does not know. The text frames ping and pong are not JSON.
//
//contract:file runner 1 OverSire runner channel

// A short record of the history of one coding agent session. The Status job reads it. `oversire digest` makes it.
// The cases are in fixtures/session-digest (input in fixtures/session-digest/<harness>/<case>.jsonl). Lengths
// count Unicode code points.
//
//contract:file session-digest 1 OverSire session digest

// The live view of one agent session. Route: GET /v1/sessions/{id}/stream on the daemon of the machine of the
// session, a WebSocket with Member access. Text frames are JSON: StreamClientFrame from the client,
// StreamDaemonFrame from the daemon. Binary frames are op (1 byte) | seq (8 bytes, big endian, unsigned) | data.
// op 1: snapshot, a full repaint of the screen in ANSI. op 2: output bytes of the terminal. op 3: input bytes from
// the client (seq is 0, the daemon ignores it). In a daemon frame, seq is the byte count of all the binary data
// that the daemon sent on this socket, this frame included. The client acks the last seq that it has drawn. The
// daemon stops when 512 KiB are not acked. It sends a new snapshot to a viewer that is 5 s late. A terminal view
// gets a snapshot after each attach and after each resize.
//
//contract:file session-stream 1 OverSire session stream

// The screenshot baskets of the home daemon (OVERSIRE-1324). A client uploads a PNG or a JPEG with POST
// /v1/snaps/shots?basket=&project=&app=&title=&kind= (the body is the image; 413 too large, 415 wrong type, 507
// the store is full) and gets SnapAdded. GET /v1/snaps gives SnapList, GET /v1/snaps/{id} gives SnapBasket with
// the ticket text, GET /v1/snaps/{id}/shots/{shot}/image[?rendered=1] gives the PNG, PUT /v1/snaps/{id} takes
// SnapSet (409 for an old revision), DELETE removes the basket, and POST /v1/snaps/{id}/send takes SnapSend and
// gives SnapSendResult. Images never leave the home, except by a send.
//
//contract:file snap 1 OverSire screenshot baskets

// The light of the menu bar: GET /v1/status-light and the frame statusLight (OVERSIRE-1323).
//
//contract:file status-light 1 OverSire status light

// The records of the state that OverSire owns. Each record type is one collection. Dates are ISO 8601.
//
//contract:file store 2 OverSire store

// The WebSocket GET /v1/stream (OVERSIRE-1331). The client sends FeedSub, the ClientState of notice.json and the
// text ping. The daemon sends the frames with the field t. A frame is a hint: the client reads the data again with
// GET.
//
//contract:file stream 1 OverSire live stream

// The only output of an AI job. The user accepts or dismisses it. An accepted proposal becomes a vendor write, a
// work order or a memory entry. Dates are ISO 8601 UTC.
//
//contract:file suggestion 2 OverSire suggestion

// The test map of a repo (OVERSIRE-633). It tells which tests a changed path needs. The home daemon keeps it in
// the group store with a history. The behavior and the derived views are in the Verify tickets for the maps. They
// can add optional fields with no new version.
//
//contract:file test-map 1 OverSire test maps

// The token use of the agent sessions. Each daemon reads the transcripts and the usage of the sessions of its
// machine, and makes one TokenUsage row for each model message. A member daemon sends its new rows to home (POST
// /v1/usage/rows, TokenUsageAppend). Home keeps all rows and answers GET /v1/usage (TokenUsagePage). A row is not
// an event row: it stays in the group. No row and no subagentTask goes to the cloud. Not billing.json: that file
// holds the cloud AI credits.
//
//contract:file token-usage 1 OverSire token usage

// The poll of the vendors on the home daemon: the state of the accounts, and the request for a read.
//
//contract:file vendor-data 1 OverSire vendor data

// The findings of the Verify detectors (OVERSIRE-633). A detector reads the CI runs and the ledger and finds
// waste. Each finding has the evidence, a severity and a state.
//
//contract:file verify-finding 1 OverSire Verify findings

// The write of the weekly AI job of the findings (OVERSIRE-640). The AI ranks the findings, tells why, gives a fix
// type and writes the What changed note. The AI never changes the state of a finding.
//
//contract:file verify-findings-ai 1 OverSire Verify findings AI

// The Verify broker and ledger (OVERSIRE-633). The daemon runs test commands through one queue with slots. The
// home daemon keeps one ledger of the results by key. A pass answers later requests from the cache. The types here
// are the answers of the /v1/verify routes, the machine-to-machine claim types and the settings. Times are ISO
// 8601 text. Command lines and test output stay on the home daemon.
//
//contract:file verify-run 1 OverSire Verify runs

// GET /v1/verify/stats (OVERSIRE-639). The daemon computes the stats from its ledger and its queue.
//
//contract:file verify-stats 1 OverSire Verify stats

// Paired browsers (OVERSIRE-1193). A browser pairs one time with a 6-digit code. The home keeps one session for
// each browser. The browser holds its token in an HttpOnly cookie. No type of this file holds a session token.
//
//contract:file web 1 OverSire browser access

// The data of the reads that the web pages of home, items, projects and epics use (OVERSIRE-1304).
//
//contract:file work 1 OverSire work pages

// Typed orders from the hub to a runner device. There is no shell order. Dates are ISO 8601 UTC.
//
//contract:file work-order 1 OverSire work orders
