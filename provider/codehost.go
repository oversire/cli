package provider

import (
	"context"

	"github.com/oversire/cli/wire"
)

// CodeHost is the layer of the pull requests.
type CodeHost interface {
	Provider
	RepoRef(path string) wire.RepoRef          // no I/O
	Repos(ctx context.Context) ([]Repo, error) // no archived repos
	Changes(ctx context.Context, r wire.RepoRef, f ChangeFilter) ([]ChangeRequest, error)
	CommitMessage(ctx context.Context, r wire.RepoRef, sha string) (string, error)
	Perform(ctx context.Context, c wire.ChangeRef, a wire.ChangeAction) error // release 2
}

type Repo struct {
	Ref     wire.RepoRef `json:"ref"`
	Private bool         `json:"isPrivate"`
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

// ChangeRequest is an entry of the prs doc. It is a superset of wire.CIPullRef.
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
	CommitFiles(ctx context.Context, r wire.RepoRef, sha string) ([]string, error)
}

// RepoWebhook is a webhook of a repo.
type RepoWebhook struct {
	ID, URL    string
	Active     bool
	LastStatus int // the HTTP status of the last delivery, 0 for none
}

type RepoWebhookSpec struct {
	URL, Secret string
	Events      []string
}

type RepoWebhookManager interface {
	RepoWebhooks(ctx context.Context, repo string) ([]RepoWebhook, error)
	SaveRepoWebhook(ctx context.Context, repo, id string, h RepoWebhookSpec) (RepoWebhook, error) // id "" makes one
	DeleteRepoWebhook(ctx context.Context, repo, id string) error                                 // no error when it is gone
}

// OwnerLister gives the owners whose repos the login can pick.
type OwnerLister interface {
	Owners(ctx context.Context) (user string, orgs []string, err error)
}

type BranchDeleter interface {
	ChangesOfBranch(ctx context.Context, r wire.RepoRef, branch string) ([]ChangeRequest, error) // all states, newest first
	DeleteBranch(ctx context.Context, r wire.RepoRef, name string) error                         // no error when it is gone; release 2
}

type ChangeDraft struct {
	Head, Base, Title, Body string // Base "": the default branch
}

type ChangeOpener interface {
	DefaultBranch(ctx context.Context, r wire.RepoRef) (string, error)
	OpenChange(ctx context.Context, r wire.RepoRef, d ChangeDraft) (ChangeRequest, error)               // release 2
	UpdateChange(ctx context.Context, r wire.RepoRef, number int, d ChangeDraft) (ChangeRequest, error) // release 2
}

type ChangeSearcher interface {
	SearchChanges(ctx context.Context, query string, limit int) ([]ChangeRequest, error)
}

type CollaboratorLister interface {
	Collaborators(ctx context.Context, r wire.RepoRef) ([]wire.PersonRef, error)
}

type CommitChecker interface {
	Checks(ctx context.Context, r wire.RepoRef, sha string) ([]wire.CICheck, error) // no runs of the CI of this host
}

type ChangeFile struct {
	Path    string          `json:"path"`
	OldPath string          `json:"oldPath,omitempty"`
	Status  wire.FileStatus `json:"status"`
	Added   int             `json:"added"`
	Removed int             `json:"removed"`
	Binary  bool            `json:"binary"`
	Patch   *string         `json:"patch,omitempty"` // nil: the host left it out
}

type ChangeFilesReader interface {
	ChangeFiles(ctx context.Context, c wire.ChangeRef) ([]ChangeFile, error)
}
