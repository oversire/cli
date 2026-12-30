package contract

import "time"

// Go-only: the definitions of the contract that no Go type of a module has. TestSchemas reads them. Most of them are
// values or messages of the cloud.

// The raw value of RunStatus: queued, in_progress or completed. A vendor state that the adapter does not map
// passes through.
//
//contract:ci CIRunStatus
type CIRunStatus string

// A UTC day, YYYY-MM-DD.
//
//contract:ci-stats Day pattern=^[0-9]{4}-[0-9]{2}-[0-9]{2}$
type StatsDay string

//contract:prices Day format=date pattern=^\d{4}-\d{2}-\d{2}$
type PriceDay string

// The ISO week of the run, for example 2026-W50.
//
//contract:verify-findings-ai Week pattern=^[0-9]{4}-W[0-9]{2}$
type Week string

// r- and the short id of the epic or the key of the parent in lower case, for example r-4a44bd or r-oversire-1097.
// A next run of the same scope adds a suffix.
//
//contract:conduct RunID pattern=^r-[a-z0-9-]{1,60}$
type ConductRunID string

//contract:runbook RunID pattern=^rb_[0-9a-f]{8}$
type RunbookRunID string

// Unique in a runbook. Lowercase.
//
//contract:runbook StepID pattern=^[a-z0-9-]+$ minLength=1 maxLength=40
type StepID string

// The name of a repo of the workspace: its folder name, for example oversire.
//
//contract:conduct Repo pattern=^[a-z0-9][a-z0-9._-]*$ maxLength=60
type Repo string

// An absolute path on the machine of the run.
//
//contract:conduct Path minLength=1 maxLength=1024
type Path string

// A git commit, abbreviated or full.
//
//contract:conduct Sha pattern=^[0-9a-f]{7,40}$
type Sha string

// Repo to commit.
//
//contract:conduct Shas
type Shas map[string]Sha

// The name of an agent harness, for example claude, codex or opencode. Open set.
//
//contract:conduct Harness pattern=^[a-z0-9][a-z0-9-]*$
type Harness string

// Opaque and stable. The agent-wire Account.ID: a hash of the vendor account id, never the email. A token or key:
// the agentwire.TokenAccount hash of the value (domain-separated SHA-256), made by home at set time and by visor
// at session start, so both give the same id.
//
//contract:agent-account AgentAccountID pattern=^[A-Za-z0-9._-]{1,128}$
type AgentAccountID string

// The agent-wire window key, from the window length. Open set.
//
//contract:agent-account AgentLimitWindowKey enum=five_hour|daily|weekly|monthly|custom
type AgentLimitWindowKey string

// One window of an account: the key, or key/scope when the window has a scope, for example weekly/opus.
//
//contract:agent-account WindowRef pattern=^[a-z_]+(/[^/:\s]{1,64})?$
type WindowRef string

// The op and its payload. A WorkOrder and a WorkOrderDraft hold these two fields at their top level.
//
//contract:work-order
//contract:raw {"oneOf": [
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionStart"}, "payload": {"$ref": "actions.json#/$defs/LaunchRequest"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionStop"}, "payload": {"$ref": "#/$defs/SessionPayload"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionRead"}, "payload": {"$ref": "#/$defs/ReadPayload"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionSend"}, "payload": {"$ref": "#/$defs/SendPayload"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionHistory"}, "payload": {"$ref": "#/$defs/HistoryPayload"}}, "required": ["op", "payload"]}]}
type SessionOrder any

// The proposal of a suggestion. On accept, the hub makes a WorkOrder from it.
//
//contract:work-order
//contract:raw {"allOf": [{"$ref": "#/$defs/SessionOrder"}]}
type WorkOrderDraft struct {
	// The AgentRuntime provider id, for example orca or oversire.
	Runtime string `json:"runtime" contract:"ref=refs.ProviderID"`
	// The runner device. Missing: the hub picks a runner with the runtime.
	Runner string `json:"runner,omitempty"`
	Op     string `json:"op" contract:"enum=sessionStart|sessionStop|sessionRead|sessionSend|sessionHistory"`
	// Go-only: the payload of the op.
	Payload any `json:"payload" contract:"type=object"`
}

// Collection runners, one record for each runner device (id = device). Only the hub writes it, on each hello and
// close.
//
//contract:runner
type RunnerState struct {
	Device   string   `json:"device" contract:"minLength=1"`
	Version  string   `json:"version"`
	Contract int      `json:"contract"`
	Runtimes []string `json:"runtimes" contract:"items.ref=refs.ProviderID"`
	OS       string   `json:"os,omitempty"`
	// Go-only: orders.AllowSummary.
	Allow  any  `json:"allow,omitempty" contract:"ref=AllowSummary"`
	Online bool `json:"online"`
	// The last hello or close.
	LastSeen time.Time `json:"lastSeen" contract:"format=date-time"`
}

//contract:runner
//contract:union internal/flow/orders Hello Ack Result Session Paths Welcome Refused Order Update
type RunnerMessage any

// A JSON frame from the client to the daemon.
//
//contract:session-stream
//contract:union internal/session StreamAttach StreamAck StreamControl StreamRelease StreamSend StreamInterrupt
type StreamClientFrame any

// A JSON frame from the daemon to the client.
//
//contract:session-stream
//contract:union internal/session StreamAttached StreamResized StreamLease StreamTurns StreamEnded StreamError
type StreamDaemonFrame any

// The sub-kind. Open set. model: response. machine: test, build, git, queue, background, other. remote: ci,
// verify, git, gh, http, ssh, deps, web, mcp, tracker, review. you: approval, question, plan. tool: read, edit,
// search, mcp, other. An exec tool is machine/other.
//
//contract:agent-span AgentSpanSub minLength=1
type AgentSpanSub string

// A time with milliseconds, for example 2026-12-13T19:31:05.874Z.
//
//contract:agent-span Date format=date-time
type SpanDate string

// Plain env of the agent process, with the placeholders filled. The daemon sets it before the command runs. Keys follow
// store.json AgentEnvVar. A daemon without the launch-env feature ignores it.
//
//contract:actions LaunchEnv keys.pattern=^[A-Za-z_][A-Za-z0-9_]*$ values.maxLength=8192 maxProperties=64
type LaunchEnv map[string]string

// Secret env: env key to the secret on the home daemon. The runner gets the values from home at start
// (POST /v1/agent-secrets/resolve). The order never holds a value.
//
//contract:actions LaunchEnvSecrets keys.pattern=^[A-Za-z_][A-Za-z0-9_]*$ values.ref=AgentSecretRef maxProperties=64
type LaunchEnvSecrets map[string]any

// The target of a copy: mac (This Mac) or claude:<name>, the id of a Claude defined account. The name is lowercase;
// display labels come from the account definition in the app.
//
//contract:artifact ArtifactTarget pattern=^(mac|claude:[a-z0-9][a-z0-9-]{0,47})$
type ArtifactTarget string

// The kind of a bundle: html (a plain page), doc, canvas, report, react, or design-system (a folder that holds
// README.md, tokens.json and tokens.css).
//
//contract:artifact ArtifactKind enum=html|doc|canvas|report|react|design-system type=string
type ArtifactKind string

// The tier of a bundle: A (a plain page), B (needs a static copy), C (needs a host).
//
//contract:artifact ArtifactTier enum=A|B|C type=string
type ArtifactTier string

// The id of an artifact: a slug of its name, then a hyphen and four characters of 0-9 and a-z (no i, l, o, u).
//
//contract:artifact ArtifactId pattern=^[a-z0-9][a-z0-9-]{0,39}-[0-9a-z]{4}$
type ArtifactID string

// The key of a ticket in the tracker, for example ACME-142.
//
//contract:artifact Key pattern=^[A-Z][A-Z0-9]*-[0-9]+$
type TicketKey string

// The daemon name (config name, default the host name). Unique in a group.
//
//contract:daemon MachineName minLength=1
type MachineName string

// Open set.
//
//contract:daemon DaemonRole enum=serve|runner
type DaemonRole string

// An item key in upper case, for example OVERSIRE-374.
//
//contract:event Key pattern=^[A-Z0-9][A-Z0-9_-]*$ minLength=1 maxLength=60
type EventKey string

// domain.verb. An open set: the catalog is event-kinds.json. A reader keeps a row of a kind that it does not know.
//
//contract:event Kind pattern=^[a-z]+(\.[a-z_]+)+$ maxLength=60
type EventKind string

// Open set. merge: two or more items tell one problem, and keep stays. done: the code does it already. obsolete: the
// item is no longer valid, or it works against the vision. fold: the item is a part of parent. relate: add relation.
// vague: the item stays and needs Enhance. A decoder keeps an unknown kind. The app shows it as a line that it cannot
// apply.
//
//contract:groom GroomKind minLength=1 maxLength=40
type GroomKind string

// The first segment of a route path. These are the heads that the router accepts.
//
//contract:link RouteHead enum=home|inbox|intake|activity|work|mine|sessions|agents|queue|plan|runs|run|prs|insights|settings|project|item|epic|artifacts|pr|session|needs|groom|snap
type RouteHead string

// A route of the web UI without the scheme, for example item/OVERSIRE-400/changes or run/oversire/oversire/123. The
// first segment is a RouteHead, in any case.
//
//contract:link RoutePath maxLength=256 pattern=^[A-Za-z]+(/[A-Za-z0-9_][A-Za-z0-9._:-]{0,99}){0,4}$
type RoutePath string

// The row to show on the page, for example a sub-item key.
//
//contract:link Focus pattern=^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$
type Focus string

// The answer of GET /v1/project-looks, by the upper-case project identifier.
//
//contract:project-look ProjectLooks values.ref=ProjectLook
type ProjectLooks map[string]any

// Open set: plane, github, github-actions, orca, and later vendors.
//
//contract:refs ProviderID pattern=^[a-z0-9][a-z0-9-]*$
type ProviderID string

// The item key in upper case, for example SLING-170. The group of a code review is .wt/<key in lower case>.
//
//contract:review Key pattern=^[A-Z0-9][A-Z0-9_-]*$ minLength=1 maxLength=60
type ReviewKey string

//contract:review Verdict enum=requestChanges|approve
type Verdict string

// A line, or the lines from..line, of one file. side old is a line of the base.
//
//contract:review
type CodeAnchor struct {
	Repo string `json:"repo" contract:"minLength=1"`
	Path string `json:"path" contract:"minLength=1"`
	Line int    `json:"line" contract:"minimum=1"`
	From int    `json:"from,omitempty" contract:"minimum=1"`
	Side string `json:"side,omitempty" contract:"enum=old|new"`
}

// One block of the plan.
//
//contract:review
type PlanAnchor struct {
	Block string `json:"block" contract:"minLength=1"`
}

// <harness>:<name>, for example claude:btd. The part before the colon is the harness of the account. The colon keeps
// the id apart from an observed account id (agent-account.json AgentAccountID). The name login is reserved:
// <harness>:login is the Mac login row of the prices (prices.json AccountPriceView macLogin), the usage with no defined
// account. A defined account cannot have it.
//
//contract:store AgentAccountDefID pattern=^[a-z][a-z0-9-]{0,31}:[a-z0-9][a-z0-9-]{0,47}$
type AgentAccountDefID string

// The id of a rate card. anthropic-api is the built-in reference card.
//
//contract:store RateCardID pattern=^[a-z0-9][a-z0-9-]{0,47}$
type RateCardID string

// One revision for each signal: sessions, feed, store, verify, findings, testmap, runs, reviews, artifacts, group,
// looks. A signal with no change since the start of the daemon is absent.
//
//contract:stream FeedRevisions values.minimum=0
type FeedRevisions map[string]uint64

// A message for this client only: the frame of notice.json or link.json with the field t.
//
//contract:stream
type FeedClient struct {
	T      string   `json:"t" contract:"const=client"`
	Type   string   `json:"type" contract:"enum=notice|noticeRemoved|openRoute"`
	Notice any      `json:"notice,omitempty" contract:"ref=notice.Notice"`
	IDs    []string `json:"ids,omitempty"`
	Open   any      `json:"open,omitempty" contract:"ref=link.OpenRoute"`
}

// Go-only: the members of refs.json subject, one for each kind of a SubjectRef.

//contract:refs subject/project
type ProjectSubject struct {
	Kind string `json:"kind" contract:"const=project"`
	Ref  any    `json:"ref" contract:"ref=ProjectRef"`
}

//contract:refs subject/item
type ItemSubject struct {
	Kind string `json:"kind" contract:"const=item"`
	Ref  any    `json:"ref" contract:"ref=ItemRef"`
}

//contract:refs subject/repo
type RepoSubject struct {
	Kind string `json:"kind" contract:"const=repo"`
	Ref  any    `json:"ref" contract:"ref=RepoRef"`
}

//contract:refs subject/change
type ChangeSubject struct {
	Kind string `json:"kind" contract:"const=change"`
	Ref  any    `json:"ref" contract:"ref=ChangeRef"`
}

//contract:refs subject/run
type RunSubject struct {
	Kind string `json:"kind" contract:"const=run"`
	Ref  any    `json:"ref" contract:"ref=RunRef"`
}

//contract:refs subject/job
type JobSubject struct {
	Kind string `json:"kind" contract:"const=job"`
	Ref  any    `json:"ref" contract:"ref=JobRef"`
}

//contract:refs subject/workspace
type WorkspaceSubject struct {
	Kind string `json:"kind" contract:"const=workspace"`
	Ref  any    `json:"ref" contract:"ref=WorkspaceRef"`
}

//contract:refs subject/session
type SessionSubject struct {
	Kind string `json:"kind" contract:"const=session"`
	Ref  any    `json:"ref" contract:"ref=SessionRef"`
}
