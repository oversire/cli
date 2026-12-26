package source

import (
	"context"
	"io"

	"github.com/oversire/cli/internal/vendors"
)

// Op is one change of an item, an intake item or an epic. One of the change fields is set. An id that is "@name" is
// that of the earlier operation with that As.
type Op struct {
	Call    int // the index of the call of the writer
	As      string
	Project vendors.ProjectRef // of Create, CreateIntake, CreateEpic and CreateLabel
	Item    vendors.ItemRef    // of a change of an item
	Epic    Epic               // of SetEpic and EditEpic. An empty ID of SetEpic removes the link.
	Intake  IntakeItem         // of Triage
	Cause   Cause              // of a change of a status or of the state of an epic

	Create       *ItemDraft
	CreateIntake *ItemDraft
	Patch        *ItemPatch
	AssignMe     bool
	Comment      *string // Markdown
	Relate       *RelationPatch
	Link         *LinkDraft
	File         *FileDraft
	SetEpic      bool
	Triage       *IntakeAction // a BatchWriter takes no "update": that is a Patch and a Relate
	CreateEpic   *EpicDraft
	EditEpic     *EpicPatch
	Post         *EpicPost
	CreateLabel  *LabelDraft // a later Patch.Labels can name it
}

type LinkDraft struct{ URL, Title string }

// EpicPost is an epic update. An empty Health keeps the health of the epic.
type EpicPost struct {
	Health EpicHealth
	Body   string // Markdown
}

// FileDraft is a new file of an item.
type FileDraft struct {
	Upload
	SHA256 string // of bytes that a BytesKeeper has. "": the bytes are Data.
}

// OpResult is what one operation made or changed. Ref.ID is the id of the item, the comment, the file or the label.
type OpResult struct {
	Call     int // that of the operation
	Ref      vendors.ItemRef
	Epic     string // the id of a made or changed epic
	Revision int64
}

// Batch is a list of operations that a tracker does all together or not at all.
type Batch struct {
	ID     string // "": the tracker keeps no result
	Caller string // the type, the name and the machine of the caller
	Hash   string // of the calls
	DryRun bool   // do all checks and change nothing
	Ops    []Op
}

// OpError names the operation that stopped a batch.
type OpError struct {
	Index int
	Err   error
}

func (e *OpError) Error() string { return e.Err.Error() }

func (e *OpError) Unwrap() error { return e.Err }

// BatchWriter writes a batch in one step. It keeps the results under Caller and ID: a second call with them gives the
// same results with replayed true, and changes nothing. Another Hash gives ErrOtherBatch. A batch with no Ops only asks
// for the kept results. An OpError names the operation that stopped a batch.
type BatchWriter interface {
	Apply(ctx context.Context, b Batch) (r []OpResult, replayed bool, err error)
}

// ItemDetail is what an item has apart from its fields.
type ItemDetail struct {
	Comments []Comment
	Links    []string
	Files    []Attachment
}

// DetailLister reads the details of many items in one step. The map is by item key.
type DetailLister interface {
	Details(ctx context.Context, items []vendors.ItemRef) (map[string]ItemDetail, error)
}

// BytesKeeper keeps the bytes of a file before an operation names them. PutBytes gives ErrTooLarge over the limit of
// the tracker, and ErrHash when the bytes have a different hash. The hash is SHA-256 in lowercase hex. OpenBytes gives
// the bytes, for an upload to another tracker: the caller closes them.
type BytesKeeper interface {
	HasBytes(ctx context.Context, sha256 string) (bool, error)
	PutBytes(ctx context.Context, sha256 string, r io.Reader) error
	OpenBytes(ctx context.Context, sha256 string) (io.ReadCloser, error)
}
