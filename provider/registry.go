package provider

import (
	"fmt"
	"log/slog"
	"slices"

	"github.com/oversire/cli/wire"
)

type Layer string

const (
	LayerTracker  Layer = "tracker"
	LayerCodeHost Layer = "codeHost"
	LayerCI       Layer = "ci"
)

const (
	// AuthBuiltin is the auth of a vendor that is a part of the daemon: it has no token and no form.
	AuthBuiltin = "builtin"
	// BuiltinID is the id of the ticket store of the daemon.
	BuiltinID = "oversire"
	// BuiltinAccount is the id of the one account of such a vendor. It always exists.
	BuiltinAccount = "home"
)

type FieldKind string

const (
	FieldText   FieldKind = "text"
	FieldSecret FieldKind = "secret"
	FieldURL    FieldKind = "url"
	FieldChoice FieldKind = "choice"
)

// Field is one input of the account form of a vendor.
type Field struct {
	Key, Label string
	Kind       FieldKind
	Choices    []string
	Optional   bool
	Help       string
}

// Account is one login. The code host and CI adapters accept Values["repos"] with one repo: Poll and its cursor
// then cover only this repo, and the scheduler makes one instance for each repo. All instances share the data of
// the login (ETag cache, login name).
type Account struct {
	ID     wire.AccountID
	Values map[string]string
	Token  string `json:"-"` // the value of the first secret field; never in a log
}

// String and LogValue give "<provider>:<id>", so that no print holds the token.
func (a Account) String() string { return a.ID.Provider + ":" + a.ID.ID }

func (a Account) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Descriptor tells what a vendor is and how to make its adapter.
type Descriptor struct {
	ID     string // goes into the config and the event ids; never changes after a release
	Layer  Layer
	Name   string
	Fields []Field
	Auth   []string                                   // as wire.VendorAccountRow.Auth
	CLI    *VendorCLI                                 // nil: none
	Make   func(a Account, env Env) (Provider, error) // no I/O
	Emits  []string                                   // the event kinds that the vendor writes itself
}

// Emitted tells that the vendor writes the rows of the kind itself, so the poller writes none.
func (d Descriptor) Emitted(kind string) bool { return slices.Contains(d.Emits, kind) }

// Builtin tells that the vendor is a part of the daemon.
func (d Descriptor) Builtin() bool { return slices.Contains(d.Auth, AuthBuiltin) }

// VendorCLI is the data of the command line tool of a vendor.
type VendorCLI struct {
	Binary                       string // a name, never a path
	TokenEnv, HostEnv, HostField string
	DefaultHost                  string
	AccountEnv, ProjectEnv       string
	ManagedEnv                   string
	PassEnv, LockedFlags         []string
	DeniedCommands               [][]string
	MinVersion                   string
	ProjectFlags, SkillCommand   []string
	Release                      *VendorRelease
}

// VendorRelease is where the tool comes from. Set one of TrebiEntry, GitHubRepo or Homebrew.
type VendorRelease struct {
	TrebiEntry                   string
	GitHubRepo, TagPrefix, Asset string // Asset has the slots {version}, {os}, {arch}
	Homebrew                     string
}

// Registry is the list of the vendors.
type Registry struct{ ds []Descriptor }

// NewRegistry panics on a repeated id.
func NewRegistry(ds ...Descriptor) *Registry {
	r := &Registry{}
	for _, d := range ds {
		if _, ok := r.Descriptor(d.ID); ok {
			panic("provider: repeated id " + d.ID)
		}
		r.ds = append(r.ds, d)
	}
	return r
}

func (r *Registry) Descriptor(id string) (Descriptor, bool) {
	i := slices.IndexFunc(r.ds, func(d Descriptor) bool { return d.ID == id })
	if i < 0 {
		return Descriptor{}, false
	}
	return r.ds[i], true
}

// Builtin gives the accounts that always exist: one for each vendor that is a part of the daemon.
func (r *Registry) Builtin() []wire.AccountID {
	var out []wire.AccountID
	for _, d := range r.ds {
		if d.Builtin() {
			out = append(out, wire.AccountID{Provider: d.ID, ID: BuiltinAccount})
		}
	}
	return out
}

// Descriptors gives the vendors of l in the order of NewRegistry.
func (r *Registry) Descriptors(l Layer) []Descriptor {
	var out []Descriptor
	for _, d := range r.ds {
		if d.Layer == l {
			out = append(out, d)
		}
	}
	return out
}

// Make also checks that the adapter has the interface of its layer and the id of the account.
func (r *Registry) Make(a Account, env Env) (Provider, error) {
	d, ok := r.Descriptor(a.ID.Provider)
	if !ok {
		return nil, fmt.Errorf("OverSire does not know the vendor %q.", a.ID.Provider)
	}
	if d.Make == nil {
		return nil, fmt.Errorf("OverSire has no adapter for %s.", d.Name)
	}
	p, err := d.Make(a, env)
	if err != nil {
		return nil, err
	}
	switch d.Layer {
	case LayerTracker:
		ok = is[Tracker](p)
	case LayerCodeHost:
		ok = is[CodeHost](p)
	case LayerCI:
		ok = is[CIProvider](p)
	default:
		ok = false
	}
	if !ok {
		return nil, fmt.Errorf("The adapter of %s does not have the layer %q.", d.Name, d.Layer)
	}
	if p.ID() != d.ID || p.Account() != a.ID {
		return nil, fmt.Errorf("The adapter of %s does not have the id of the account %s.", d.Name, a)
	}
	return p, nil
}
