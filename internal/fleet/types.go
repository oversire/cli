package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// Rows writes the rows of the daemon (capture.Writer).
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

// StateOwner is the answer of GET /v1/state-owner: who has the state of the automatic work.
type StateOwner struct {
	Owner string `json:"owner"`
	Text  string `json:"text,omitempty"`
}

// Values of StateOwner.Owner.
const (
	OwnerDaemon = "daemon"
	OwnerApp    = "app"
	OwnerNone   = "none"
)

// DeviceKind: DeviceDaemon is a machine of the group, DeviceApp an app on a machine without a daemon,
// DeviceCLI an oversire CLI with no daemon on its machine, DeviceWeb a paired browser.
type DeviceKind string

const (
	DeviceDaemon DeviceKind = "daemon"
	DeviceApp    DeviceKind = "app"
	DeviceCLI    DeviceKind = "cli"
	DeviceWeb    DeviceKind = "web"
)

// GroupMember is one machine (daemon) of the group.
type GroupMember struct {
	Machine  string     `json:"machine"`
	Host     string     `json:"host"`
	Addrs    []string   `json:"addrs"`
	Port     int        `json:"port"`
	Roles    []string   `json:"roles"`
	JoinedAt time.Time  `json:"joinedAt"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
	Version  string     `json:"version,omitempty"` // the CLI version; each member writes its own entry
}

// GroupDevice is one credential holder: a daemon, an app or a CLI.
type GroupDevice struct {
	DeviceID string     `json:"deviceId"`
	Name     string     `json:"name"`
	Kind     DeviceKind `json:"kind"`
	Machine  string     `json:"machine"`
	IssuedBy string     `json:"issuedBy"`
	IssuedAt time.Time  `json:"issuedAt"`
	LastSeen *time.Time `json:"lastSeen,omitempty"` // the last call of the device to this daemon
}

type RemovedMember struct {
	Machine string    `json:"machine"`
	At      time.Time `json:"at"`
}

// GroupCloud is the cloud hub of a group.
type GroupCloud struct {
	Hub     string `json:"hub"`
	Account string `json:"account"`
}

// Group is the "My machines" group. It never holds the secret. Only a JoinResult holds it.
type Group struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Home    string          `json:"home"`
	Version int             `json:"version"`
	Members []GroupMember   `json:"members"`
	Devices []GroupDevice   `json:"devices"`
	Revoked []string        `json:"revoked"`
	Removed []RemovedMember `json:"removed"`
	Cloud   *GroupCloud     `json:"cloud,omitempty"`
	// HomeEpoch increases at each change of the home. A merge takes home and homeEpoch from the side with the higher
	// homeEpoch, so an old home that comes back does not set its stale home again. Absent means 0.
	HomeEpoch int `json:"homeEpoch,omitempty"`
}

// GroupInvite is a join code that a member made.
type GroupInvite struct {
	Code      string    `json:"code"`
	Via       string    `json:"via"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// JoinRequest is the body of POST /v1/group/join and POST /v1/group/requests.
// Code is empty for a request that waits for approval.
type JoinRequest struct {
	Code    string     `json:"code,omitempty"`
	Machine string     `json:"machine"`
	Host    string     `json:"host"`
	Addrs   []string   `json:"addrs,omitempty"`
	Port    int        `json:"port,omitempty"`
	Roles   []string   `json:"roles,omitempty"`
	Kind    DeviceKind `json:"kind"`
	Nonce   string     `json:"nonce"`
}

// JoinPending is a join request that waits for approval. Both sides show Confirm.
type JoinPending struct {
	Request   string    `json:"request"`
	Confirm   string    `json:"confirm"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// DeviceCredential holds a token that is opaque to clients.
type DeviceCredential struct {
	DeviceID string `json:"deviceId"`
	Token    string `json:"token"`
}

// JoinResult is an accepted join. Only a result for DeviceDaemon holds Secret (base64 of 32 bytes).
type JoinResult struct {
	Group      Group            `json:"group"`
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

// LeaseRequest is the body of POST /v1/leases/{name} on the home daemon.
type LeaseRequest struct {
	Holder     string `json:"holder"` // the store device id of the app
	HolderName string `json:"holderName"`
	TTLSeconds int    `json:"ttlSeconds"`
	Take       bool   `json:"take,omitempty"` // Ignored by the route. Apps before OVERSIRE-1019 send it.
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

// Lease is one named lease: one holder until Until. Epoch increases at each new holder.
type Lease struct {
	Name       string    `json:"name"`
	Holder     string    `json:"holder"`
	HolderName string    `json:"holderName"`
	Epoch      int       `json:"epoch"`
	Until      time.Time `json:"until"`
	Reads      string    `json:"reads,omitempty"` // ReadsDaemon or empty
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

// StoreOp is one write to a synced collection. Last write wins for each collection and id, by HLC.
type StoreOp struct {
	Schema     int             `json:"schema"`
	Collection string          `json:"collection"`
	ID         string          `json:"id"`
	Op         StoreOpKind     `json:"op"`
	Record     json.RawMessage `json:"record,omitempty"` // missing for a delete
	HLC        string          `json:"hlc"`
	Device     string          `json:"device"`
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

// OpenRoute is one open of a route in the app.
type OpenRoute struct {
	ID     string     `json:"id"`
	Path   string     `json:"path"`
	Focus  string     `json:"focus,omitempty"`
	Source OpenSource `json:"source"`
	Daemon string     `json:"daemon"`
	Agent  string     `json:"agent,omitempty"`
}

const FrameOpenRoute = "openRoute"

// OpenRouteFrame is the frame on the WebSocket of the app that opens a route.
type OpenRouteFrame struct {
	Type string    `json:"type"`
	Open OpenRoute `json:"open"`
}

// OpenRequest is the body of POST /v1/open.
type OpenRequest struct {
	Path  string `json:"path"`
	Focus string `json:"focus,omitempty"`
	On    string `json:"on,omitempty"`
	Agent string `json:"agent,omitempty"`
}

// OpenHow tells how the daemon chose the app.
type OpenHow string

const (
	OpenByClick OpenHow = "click"
	OpenByInput OpenHow = "input"
	OpenOn      OpenHow = "on"
)

// OpenResult is the answer of POST /v1/open.
type OpenResult struct {
	ID      string  `json:"id"`
	Machine string  `json:"machine"`
	How     OpenHow `json:"how"`
	Idle    *int    `json:"idle,omitempty"`
	Group   string  `json:"group,omitempty"`
}
