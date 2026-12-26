// Package plane is the Plane adapter of the tracker layer.
package plane

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

const (
	id        = "plane"
	cloudHost = "https://api.plane.so"
)

// HTTP is *http.Client. It follows no redirects and has no total timeout: Go keeps a header such as X-Api-Key on a
// redirect to a different host.
type HTTP interface {
	Do(*http.Request) (*http.Response, error)
}

// Env is the I/O of the Plane adapter.
type Env struct {
	HTTP  HTTP
	Gates *vendors.Gates
	Now   func() time.Time
	Log   *slog.Logger
}

// Descriptor tells what Plane is and how to make its adapter.
func Descriptor(env Env) vendors.Descriptor {
	return vendors.Descriptor{
		ID: id, Layer: vendors.LayerTracker, Name: "Plane",
		Fields: []vendors.Field{
			{Key: "workspace", Label: "Workspace", Kind: vendors.FieldText, Help: "The slug in the Plane URL."},
			{Key: "host", Label: "Host", Kind: vendors.FieldURL, Optional: true, Help: cloudHost},
			{Key: "token", Label: "API token", Kind: vendors.FieldSecret},
		},
		Auth: []string{"token"},
		CLI: &vendors.VendorCLI{
			Binary: "plane-cli", TokenEnv: "PLANE_API_KEY", HostEnv: "PLANE_HOST", HostField: "host", DefaultHost: cloudHost,
			AccountEnv: "PLANE_WORKSPACE", ProjectEnv: "PLANE_PROJECT", ManagedEnv: "PLANE_MANAGED_BY",
			LockedFlags: []string{"--api-key", "-k", "--host", "--workspace", "-w"},
			DeniedCommands: [][]string{{"auth", "login"}, {"auth", "logout"}, {"auth", "workspace", "add"},
				{"auth", "workspace", "remove"}, {"config", "set"}, {"listen"}, {"serve"}},
			MinVersion: "0.2.2", ProjectFlags: []string{"--project", "-p"}, SkillCommand: []string{"skill"},
			Release: &vendors.VendorRelease{TrebiEntry: id},
		},
		Make: func(a vendors.Account) (vendors.Adapter, error) {
			t, err := newTracker(a, env)
			if err != nil {
				return nil, err
			}
			return t, nil
		},
	}
}
