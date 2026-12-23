// Package plane is the Plane adapter of the tracker layer.
package plane

import "github.com/oversire/cli/provider"

const (
	id        = "plane"
	cloudHost = "https://api.plane.so"
)

// Descriptor tells what Plane is and how to make its adapter.
func Descriptor() provider.Descriptor {
	return provider.Descriptor{
		ID: id, Layer: provider.LayerTracker, Name: "Plane",
		Fields: []provider.Field{
			{Key: "workspace", Label: "Workspace", Kind: provider.FieldText, Help: "The slug in the Plane URL."},
			{Key: "host", Label: "Host", Kind: provider.FieldURL, Optional: true, Help: cloudHost},
			{Key: "token", Label: "API token", Kind: provider.FieldSecret},
		},
		Auth: []string{"token"},
		CLI: &provider.VendorCLI{
			Binary: "plane-cli", TokenEnv: "PLANE_API_KEY", HostEnv: "PLANE_HOST", HostField: "host", DefaultHost: cloudHost,
			AccountEnv: "PLANE_WORKSPACE", ProjectEnv: "PLANE_PROJECT", ManagedEnv: "PLANE_MANAGED_BY",
			LockedFlags: []string{"--api-key", "-k", "--host", "--workspace", "-w"},
			DeniedCommands: [][]string{{"auth", "login"}, {"auth", "logout"}, {"auth", "workspace", "add"},
				{"auth", "workspace", "remove"}, {"config", "set"}, {"listen"}, {"serve"}},
			MinVersion: "0.2.2", ProjectFlags: []string{"--project", "-p"}, SkillCommand: []string{"skill"},
			Release: &provider.VendorRelease{TrebiEntry: id},
		},
		Make: func(a provider.Account, env provider.Env) (provider.Provider, error) {
			t, err := newTracker(a, env)
			if err != nil {
				return nil, err
			}
			return t, nil
		},
	}
}
