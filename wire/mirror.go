package wire

import (
	"encoding/json"
	"time"
)

// The mirror feed of the home daemon. Contract: mirror.json.

//contract:mirror
type MirrorKind string

const (
	MirrorProject  MirrorKind = "project"
	MirrorItem     MirrorKind = "item"
	MirrorRuns     MirrorKind = "runs"
	MirrorPRs      MirrorKind = "prs"
	MirrorActivity MirrorKind = "activity"
	MirrorSettings MirrorKind = "settings"
	MirrorCatalog  MirrorKind = "catalog"
	MirrorCIJobs   MirrorKind = "ciJobs"
	MirrorCIChecks MirrorKind = "ciChecks"
	MirrorCIState  MirrorKind = "ciState"
	// MirrorCIHistory is the runs of one day with the jobs. The feature is ci-history.
	MirrorCIHistory MirrorKind = "ciHistory"
)

// Valid tells if k is a kind of the contract.
func (k MirrorKind) Valid() bool {
	switch k {
	case MirrorProject, MirrorItem, MirrorRuns, MirrorPRs, MirrorActivity, MirrorSettings, MirrorCatalog:
		return true
	}
	return k.IsCI()
}

// IsCI tells if k is one of the CI kinds. A reader asks for them with the query with=ci.
func (k MirrorKind) IsCI() bool {
	switch k {
	case MirrorCIJobs, MirrorCIChecks, MirrorCIState, MirrorCIHistory:
		return true
	}
	return false
}

// One doc of the feed. id by kind: project is <storeKey>, item is <storeKey>/<itemId>, runs and prs are
// <owner>/<repo>, activity is the entry id, settings and catalog are home, ciJobs is
// <owner>/<repo>/<run>/<attempt>, ciChecks is <owner>/<repo>/<sha>, ciHistory is <owner>/<repo>/<yyyy-mm-dd> (the
// UTC day of createdAt of the runs; a large day splits to <owner>/<repo>/<yyyy-mm-dd>/<n>), ciState is home. v is
// the version of the body type: a reader skips a higher v. The daemon sets hash (sha256 of the body bytes, hex)
// and seq. A deleted doc is a tombstone and has no body.
//
// Go-only: the daemon reads the bodies of runs, prs and the CI kinds (package ci). The source does not set Hash
// and Seq.
//
//contract:mirror
type MirrorDoc struct {
	Kind MirrorKind `json:"kind"`
	ID   string     `json:"id" contract:"minLength=1"`
	V    int        `json:"v" contract:"minimum=1"`
	Hash string     `json:"hash"`
	// The place of the last change of the doc in the feed.
	Seq int64 `json:"seq" contract:"minimum=0"`
	// When the source made the doc.
	At      time.Time `json:"at"`
	Deleted bool      `json:"deleted,omitempty"`
	// The daemon reads the bodies of `runs`, `prs` (only CIPullRef), `ciJobs`, `ciChecks`, `ciState` and
	// `ciHistory` (ci.json). It does not read the other bodies.
	Body json.RawMessage `json:"body,omitempty" contract:"type=object"`
}

// The state of the feed. epoch changes when the feed starts again (a new home, a reset). floor is the lowest seq
// that a reader can continue from. ready is true after all docs are in the feed. source is the app device that put
// the docs of an older version. sourceOnline is true when a WebSocket client of the source is connected.
//
//contract:mirror
type MirrorHead struct {
	Epoch         string         `json:"epoch" contract:"minLength=1"`
	Head          int64          `json:"head" contract:"minimum=0"`
	Floor         int64          `json:"floor" contract:"minimum=0"`
	Ready         bool           `json:"ready"`
	Source        string         `json:"source,omitempty"`
	SourceName    string         `json:"sourceName,omitempty"`
	SourceMachine string         `json:"sourceMachine,omitempty"`
	AppVersion    string         `json:"appVersion,omitempty"`
	PublishedAt   *time.Time     `json:"publishedAt,omitempty"`
	SourceOnline  bool           `json:"sourceOnline,omitempty"`
	Readers       []MirrorReader `json:"readers,omitempty"`
}

// A client that read the feed.
//
//contract:mirror
type MirrorReader struct {
	Machine string `json:"machine" contract:"minLength=1"`
	Name    string `json:"name"`
	Device  string `json:"device,omitempty"`
	// The last seq that it read.
	Head   int64     `json:"head" contract:"minimum=0"`
	SeenAt time.Time `json:"seenAt"`
}

// The answer of GET /v1/mirror/docs?after=&limit=&epoch=. The docs have seq above after. next is the cursor for
// the next page. more is true when the page is not the last one. reset is true when epoch is not the epoch of the
// feed, or when after is below floor: the reader drops its docs and reads from 0. The body can be gzip.
//
//contract:mirror
type MirrorPage struct {
	Epoch string      `json:"epoch" contract:"minLength=1"`
	Docs  []MirrorDoc `json:"docs"`
	Next  int64       `json:"next" contract:"minimum=0"`
	More  bool        `json:"more"`
	Reset bool        `json:"reset"`
}

type MirrorIndexEntry struct {
	Kind MirrorKind `json:"kind"`
	ID   string     `json:"id" contract:"minLength=1"`
	Hash string     `json:"hash"`
}

// The answer of GET /v1/mirror/index: the kind, id and hash of each live doc. The source of an older version
// compares it with its own docs.
//
//contract:mirror
type MirrorIndex struct {
	Epoch string             `json:"epoch" contract:"minLength=1"`
	Head  int64              `json:"head" contract:"minimum=0"`
	Docs  []MirrorIndexEntry `json:"docs"`
}
