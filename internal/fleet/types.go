package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// Rows writes the rows of the daemon (session.Writer).
type Rows interface {
	Add(ctx context.Context, d event.Draft)
}

// Peer is one node of `tailscale status --json`.
type Peer struct {
	Name   string // HostName
	DNS    string // DNSName without the last dot
	Addrs  []netip.Addr
	Online bool
	OS     string
}

// ErrTailscaleDown is a Tailscale CLI that gives text in place of JSON, for example "The Tailscale GUI failed to start".
var ErrTailscaleDown = errors.New("Tailscale does not answer") //nolint:staticcheck // ST1005: Tailscale is a name.

// NoWindowsHome is why a Windows machine does not become the home and runs nothing as home.
const NoWindowsHome = "A Windows machine cannot be the home. The home is a macOS or a Linux machine."

// FeatureActions is the value of the features of a daemon that has the table of actions.
const FeatureActions = "actions"

// FeatureTickets is the value of the features of a daemon that has the built-in ticket store.
const FeatureTickets = "tickets"

// The answer of GET /v1/state-owner on the home: who has the state of the automatic work. daemon: the daemon owns
// it. app: an app holds the automations lease. none: the daemon waits for the app of the home, and text says so.
// On a Windows home, text says that Windows cannot be the home, and the daemon runs nothing. POST /v1/state-owner
// gives the state to the daemon: only the caller that can hold the lease, no agent, HTTP 409 while an app holds
// the lease.
//
//contract:daemon
type StateOwner struct {
	Owner string `json:"owner" contract:"enum=daemon|app|none"`
	Text  string `json:"text,omitempty" contract:"minLength=1"`
}

// Values of StateOwner.Owner.
const (
	OwnerDaemon = "daemon"
	OwnerApp    = "app"
	OwnerNone   = "none"
)

// daemon: a machine of the group. app: an app on a machine without a daemon. cli: an oversire CLI with no daemon
// on its machine. It has the rights of loopback on the daemons of the group, except the host-only routes. web: a
// paired browser (web.json). It has no group credential.
//
//contract:daemon
type DeviceKind string

const (
	DeviceDaemon DeviceKind = "daemon"
	DeviceApp    DeviceKind = "app"
	DeviceCLI    DeviceKind = "cli"
	DeviceWeb    DeviceKind = "web"
)

// One machine (daemon) of the group.
//
//contract:daemon
type GroupMember struct {
	Machine string `json:"machine" contract:"ref=MachineName"`
	// The host name.
	Host string `json:"host"`
	// The addresses that other members dial, for example Tailscale addresses.
	Addrs    []string   `json:"addrs"`
	Port     int        `json:"port" contract:"minimum=1 maximum=65535"`
	Roles    []string   `json:"roles" contract:"items.ref=DaemonRole"`
	JoinedAt time.Time  `json:"joinedAt"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
	// The CLI version of the member. Each member writes its own entry.
	Version string `json:"version,omitempty"` // the CLI version; each member writes its own entry
}

// One credential holder.
//
//contract:daemon
type GroupDevice struct {
	DeviceID string     `json:"deviceId" contract:"minLength=1"`
	Name     string     `json:"name"`
	Kind     DeviceKind `json:"kind"`
	Machine  string     `json:"machine" contract:"ref=MachineName"`
	// The member that issued the credential.
	IssuedBy string    `json:"issuedBy" contract:"ref=MachineName"`
	IssuedAt time.Time `json:"issuedAt"`
	// The last call of the device with its credential to this daemon. Absent: no call yet, or an old daemon.
	LastSeen *time.Time `json:"lastSeen,omitempty"` // the last call of the device to this daemon
}

type RemovedMember struct {
	Machine string    `json:"machine" contract:"ref=MachineName"`
	At      time.Time `json:"at"`
}

// GroupCloud is the cloud hub of a group.
type GroupCloud struct {
	// The hub URL.
	Hub string `json:"hub" contract:"minLength=1"`
	// The OverSire account id.
	Account string `json:"account" contract:"minLength=1"`
}

// The My machines group. It never holds the secret. Only a JoinResult holds it.
//
//contract:daemon
type Group struct {
	ID   string `json:"id" contract:"minLength=1"`
	Name string `json:"name"`
	// The member that keeps the home store.
	Home string `json:"home" contract:"ref=MachineName"`
	// Increases on each change.
	Version int           `json:"version" contract:"minimum=1"`
	Members []GroupMember `json:"members"`
	Devices []GroupDevice `json:"devices"`
	// The revoked device ids.
	Revoked []string `json:"revoked"`
	// The removed members.
	Removed []RemovedMember `json:"removed"`
	// The cloud hub of the group, when the group uses one.
	Cloud *GroupCloud `json:"cloud,omitempty"`
	// Increases at each change of the home. In a merge, the roster with the higher homeEpoch gives home and
	// homeEpoch. Thus an old home that comes back does not set its stale home again. Absent means 0.
	HomeEpoch int `json:"homeEpoch,omitempty" contract:"minimum=0 default=0"`
}

// A join code that a member made.
//
//contract:daemon
type GroupInvite struct {
	Code string `json:"code" contract:"minLength=1"`
	// The member that made the code.
	Via       string    `json:"via" contract:"ref=MachineName"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// The body of POST /v1/group/join and POST /v1/group/requests. code is absent for a request that waits for
// approval.
//
//contract:daemon
type JoinRequest struct {
	Code    string     `json:"code,omitempty" contract:"minLength=1"`
	Machine string     `json:"machine" contract:"ref=MachineName"`
	Host    string     `json:"host"`
	Addrs   []string   `json:"addrs,omitempty"`
	Port    int        `json:"port,omitempty" contract:"minimum=1 maximum=65535"`
	Roles   []string   `json:"roles,omitempty" contract:"items.ref=DaemonRole"`
	Kind    DeviceKind `json:"kind"`
	// 16 hex characters.
	Nonce string `json:"nonce" contract:"pattern=^[0-9a-f]{16}$"`
}

// The answer of a join request that waits for approval. Both sides show confirm.
//
//contract:daemon
type JoinPending struct {
	Request   string    `json:"request" contract:"minLength=1"`
	Confirm   string    `json:"confirm" contract:"minLength=1"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// The token is opaque to clients.
//
//contract:daemon
type DeviceCredential struct {
	DeviceID string `json:"deviceId" contract:"minLength=1"`
	Token    string `json:"token" contract:"minLength=1"`
}

// The answer of an accepted join. Only a result for kind daemon holds the secret.
//
//contract:daemon
type JoinResult struct {
	Group Group `json:"group"`
	// Base64 of 32 bytes.
	Secret     string           `json:"secret,omitempty"`
	Credential DeviceCredential `json:"credential"`
}

// Status values of a join request.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
)

// Pending is an open join request, for `oversire group requests` and the app.
type Pending struct {
	Request   string     `json:"request"`
	Machine   string     `json:"machine"`
	Host      string     `json:"host"`
	Kind      DeviceKind `json:"kind"`
	Confirm   string     `json:"confirm"`
	ExpiresAt time.Time  `json:"expiresAt"`
}

// HomeMove is the answer of POST /v1/group/home and POST /v1/group/take-home.
type HomeMove struct {
	OK      bool `json:"ok"`
	Records int  `json:"records,omitempty"`
	Offline bool `json:"offline,omitempty"`
}

// HomeRecovery is the answer of POST /v1/group/recover-home. Records is 0 in a recovery: the old home does not
// answer, and the apps push their stores.
type HomeRecovery struct {
	OK            bool `json:"ok"`
	Records       int  `json:"records"`
	SilentSeconds int  `json:"silentSeconds"`
}

// RekeyBody carries a new secret from member to member after a rotate. Only daemons send and get it.
type RekeyBody struct {
	Secret string `json:"secret"`
}

// The body of POST /v1/leases/{name} (Member) on the home daemon. The app gets or renews the lease.
//
//contract:daemon
type LeaseRequest struct {
	// The store device id of the app. It stays the same across launches.
	Holder string `json:"holder" contract:"minLength=1 maxLength=200"`
	// The machine name that the other apps show.
	HolderName string `json:"holderName" contract:"minLength=1 maxLength=200"`
	// The time limit of the lease.
	TTLSeconds int `json:"ttlSeconds" contract:"minimum=30 maximum=600"`
	// Ignored. Apps before OVERSIRE-1019 send it.
	Take bool `json:"take,omitempty"` // Ignored by the route. Apps before OVERSIRE-1019 send it.
	// Reads is the query value reads: the strict decode of an old daemon refuses a new body field.
	Reads string `json:"-"`
}

// LeaseAutomations is the lease of the home that does the automatic work.
const LeaseAutomations = "automations"

// ReadsDaemon is the Reads of an app that takes the vendor data from the daemon.
const ReadsDaemon = "daemon"

// Limits of LeaseRequest.TTLSeconds.
const (
	LeaseMinTTL = 30
	LeaseMaxTTL = 600
)

// A named lease on the home daemon: one holder until the time limit. The answer of POST and GET /v1/leases/{name}.
// HTTP 409 with a Lease: another holder has it. HTTP 409 with error and home: this daemon is not home. HTTP 403
// with error and home: the caller is not the app on the home machine.
//
//contract:daemon
type Lease struct {
	// For example automations.
	Name       string `json:"name" contract:"pattern=^[a-z][a-z0-9-]{0,63}$"`
	Holder     string `json:"holder" contract:"minLength=1 maxLength=200"`
	HolderName string `json:"holderName" contract:"minLength=1 maxLength=200"`
	// Increases at each new holder. A renew keeps it.
	Epoch int       `json:"epoch" contract:"minimum=1"`
	Until time.Time `json:"until"`
	// daemon: the holder takes the vendor data from the home daemon. Absent: the holder reads the vendors.
	Reads string `json:"reads,omitempty" contract:"enum=daemon"` // ReadsDaemon or empty
}

// StoreSchema is the x-oversire-schema number of store.json.
const StoreSchema = 2

// Shapes checks a record of one collection of the home store. path names the record in the error text.
type Shapes map[string]func(record any, path string) error

// StorePageLimit is the largest count of ops in a page of GET /v1/store/ops.
const StorePageLimit = 500

// StoreOpKind is put or delete.
type StoreOpKind string

const (
	StorePut    StoreOpKind = "put"
	StoreDelete StoreOpKind = "delete"
)

// One write to a synced collection. The hub keeps an op log of them. Last write wins for each collection and id,
// by hlc.
//
//contract:store
type StoreOp struct {
	// The x-oversire-schema number of store.json that the writer uses.
	Schema     int         `json:"schema" contract:"minimum=1"`
	Collection string      `json:"collection" contract:"minLength=1"`
	ID         string      `json:"id" contract:"minLength=1"`
	Op         StoreOpKind `json:"op"`
	// The record of a put. Missing for a delete.
	Record json.RawMessage `json:"record,omitempty" contract:"type=object"`
	// Hybrid clock: milliseconds since 1970 (15 digits), a counter (6 digits) and the device id. The text order is
	// the time order.
	HLC string `json:"hlc" contract:"pattern=^[0-9]{15}-[0-9]{6}-.+$"`
	// The device id of the writer.
	Device string `json:"device" contract:"minLength=1"`
}

// StoreOps is the body of POST /v1/store/ops.
type StoreOps struct {
	Ops []StoreOp `json:"ops"`
}

// StoreApplyResult is the answer of POST /v1/store/ops: the ops that won, and the head after them.
type StoreApplyResult struct {
	Accepted []StoreOp `json:"accepted"`
	Head     int       `json:"head"`
}

// StorePull is a page of GET /v1/store/ops: the newest op of each record that changed after the cursor of the request.
// With reset, the page holds all records, and a record that is not in it is gone.
type StorePull struct {
	Ops    []StoreOp `json:"ops"`
	Cursor int       `json:"cursor"`
	More   bool      `json:"more"`
	Reset  bool      `json:"reset"`
}

// OpenSource is where an open came from (link.json OpenRoute.source).
type OpenSource string

const (
	OpenWeb OpenSource = "web"
	OpenCLI OpenSource = "cli"
)

// One open. daemon is the machine of the daemon that sends the frame (the machine of the terminal). agent is the
// agent that asked for the open.
//
//contract:link
type OpenRoute struct {
	ID     string     `json:"id" contract:"minLength=1"`
	Path   string     `json:"path" contract:"ref=RoutePath"`
	Focus  string     `json:"focus,omitempty" contract:"ref=Focus"`
	Source OpenSource `json:"source"`
	Daemon string     `json:"daemon" contract:"ref=daemon.MachineName"`
	Agent  string     `json:"agent,omitempty"`
}

const FrameOpenRoute = "openRoute"

// The frame of the daemon on the WebSocket of a client that opens links. The client shows the route.
//
//contract:link
type OpenRouteFrame struct {
	Type string    `json:"type" contract:"const=openRoute"`
	Open OpenRoute `json:"open"`
}

// The body of POST /v1/open. on names the machine of the app. Without on, the daemon picks the app with the latest
// input.
//
//contract:link
type OpenRequest struct {
	Path  string `json:"path" contract:"ref=RoutePath"`
	Focus string `json:"focus,omitempty" contract:"ref=Focus"`
	On    string `json:"on,omitempty" contract:"ref=daemon.MachineName"`
	Agent string `json:"agent,omitempty"`
}

// OpenHow tells how the daemon chose the app.
type OpenHow string

const (
	OpenByClick OpenHow = "click"
	OpenByInput OpenHow = "input"
	OpenOn      OpenHow = "on"
)

// The answer of POST /v1/open. machine is the machine of the app that got the route. how is click (the Mac of the
// click), input (the app with the latest input) or on (the machine of the request). idle is the age of the last
// input of that Mac, in seconds. group is the name of the group.
//
//contract:link
type OpenResult struct {
	ID      string  `json:"id" contract:"minLength=1"`
	Machine string  `json:"machine" contract:"ref=daemon.MachineName"`
	How     OpenHow `json:"how"`
	Idle    *int    `json:"idle,omitempty" contract:"minimum=0"`
	Group   string  `json:"group,omitempty"`
}
