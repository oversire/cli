// Package code holds the types of a code host and its seam.
package code

import (
	"context"

	"github.com/oversire/cli/internal/vendors"
)

// CodeHost is the layer of the pull requests.
type CodeHost interface {
	vendors.Adapter
	RepoRef(path string) vendors.RepoRef       // no I/O
	Repos(ctx context.Context) ([]Repo, error) // no archived repos
	Changes(ctx context.Context, r vendors.RepoRef, f ChangeFilter) ([]ChangeRequest, error)
	CommitMessage(ctx context.Context, r vendors.RepoRef, sha string) (string, error)
	Perform(ctx context.Context, c ChangeRef, a ChangeAction) error // release 2
}

type Repo struct {
	Ref     vendors.RepoRef `json:"ref"`
	Private bool            `json:"isPrivate"`
}

type ChangeFilter struct {
	Mine, ReviewRequested, IncludeDrafts bool
	Limit                                int
}

type ChangeAuthor struct {
	Login string `json:"login"`
}

type ChangeLabel struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// ChangeRequest is an entry of the prs doc. It is a superset of checks.CIPullRef.
type ChangeRequest struct {
	Number         int           `json:"number"`
	Title          string        `json:"title"`
	State          string        `json:"state"`
	Author         ChangeAuthor  `json:"author"`
	HeadRefName    string        `json:"headRefName"`
	BaseRefName    string        `json:"baseRefName"`
	URL            string        `json:"url"`
	CreatedAt      string        `json:"createdAt"`
	UpdatedAt      string        `json:"updatedAt"`
	ReviewDecision string        `json:"reviewDecision,omitempty"`
	Additions      int           `json:"additions"`
	Deletions      int           `json:"deletions"`
	IsDraft        bool          `json:"isDraft"`
	Labels         []ChangeLabel `json:"labels"` // never nil
	Body           string        `json:"body,omitempty"`
	HeadSHA        string        `json:"headSha,omitempty"`
	MergeSHA       string        `json:"mergeSha,omitempty"`
	Mine           bool          `json:"-"`
}

// CommitFileReader gives the files that a commit changed.
type CommitFileReader interface {
	CommitFiles(ctx context.Context, r vendors.RepoRef, sha string) ([]string, error)
}

// OwnerLister gives the owners whose repos the login can pick.
type OwnerLister interface {
	Owners(ctx context.Context) (user string, orgs []string, err error)
}

type BranchDeleter interface {
	ChangesOfBranch(ctx context.Context, r vendors.RepoRef, branch string) ([]ChangeRequest, error) // all states, newest first
	DeleteBranch(ctx context.Context, r vendors.RepoRef, name string) error                         // no error when it is gone; release 2
}

type ChangeDraft struct {
	Head, Base, Title, Body string // Base "": the default branch
}

type ChangeOpener interface {
	DefaultBranch(ctx context.Context, r vendors.RepoRef) (string, error)
	OpenChange(ctx context.Context, r vendors.RepoRef, d ChangeDraft) (ChangeRequest, error)               // release 2
	UpdateChange(ctx context.Context, r vendors.RepoRef, number int, d ChangeDraft) (ChangeRequest, error) // release 2
}

type ChangeSearcher interface {
	SearchChanges(ctx context.Context, query string, limit int) ([]ChangeRequest, error)
}

type CollaboratorLister interface {
	Collaborators(ctx context.Context, r vendors.RepoRef) ([]vendors.PersonRef, error)
}

type ChangeFile struct {
	Path    string     `json:"path"`
	OldPath string     `json:"oldPath,omitempty"`
	Status  FileStatus `json:"status"`
	Added   int        `json:"added"`
	Removed int        `json:"removed"`
	Binary  bool       `json:"binary"`
	Patch   *string    `json:"patch,omitempty"` // nil: the host left it out
}

type ChangeFilesReader interface {
	ChangeFiles(ctx context.Context, c ChangeRef) ([]ChangeFile, error)
}
