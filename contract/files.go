package contract

// The head of each schema file that the Go types make. TestSchemas reads it.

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

// The actions of the daemon (OVERSIRE-1252). POST /v1/actions/{id} runs one entry of the table of actions with an
// ActionRequest and answers with an AppCallResult. GET /v1/actions gives an ActionsPage. A machine that is not
// home sends the action of its own CLI to POST /v1/actions/{id} on the home daemon, with its daemon credential and
// the headers X-OverSire-Forwarded and X-OverSire-Via cli@<machine> (OVERSIRE-1027). The daemon advertises the
// feature actions.
//
//contract:file app-call 4 OverSire actions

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

// The pace of the agent accounts of the group. The home daemon compares the use of each plan limit window
// (agent-account.json) with a pace line: the part of the window that automatic work may use by now, after it keeps
// a reserve for the user. line = (100 − reserve) × time gone ÷ window length. The worst window sets the state of
// the account. The settings are on home only, in pace.json of the config folder. Routes: GET /v1/pace[?account=],
// PUT /v1/pace/settings. The events are pace.changed and pace.held (event-kinds.json). The limit data stays in
// agent-account.json.
//
//contract:file pace 1 OverSire pace

// The prices of the agent accounts as the home daemon shows them. The records are in store.json: RateCard and
// RateRow (collection rate-cards) and AccountPricing (collection agent-prices). The home daemon calculates the
// cost in one place and never stores it. GET /v1/prices gives PricesPage. GET /v1/usage with cost=1 adds UsageCost
// (token-usage.json). The app reads these views, not the collections. USD only. Money has at most 6 decimals.
//
//contract:file prices 1 OverSire prices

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

// Typed orders from the hub to a runner device. There is no shell order. Dates are ISO 8601 UTC.
//
//contract:file work-order 1 OverSire work orders
