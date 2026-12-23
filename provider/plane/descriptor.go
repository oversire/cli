// Package plane is the adapter of the Plane tracker.
package plane

import "github.com/oversire/cli/provider"

// Descriptor tells what Plane is.
func Descriptor() provider.Descriptor {
	return provider.Descriptor{
		ID: "plane", Layer: provider.LayerTracker, Name: "Plane",
		Fields: []provider.Field{
			{Key: "workspace", Label: "Workspace", Kind: provider.FieldText, Help: "The slug in the Plane URL."},
			{Key: "host", Label: "Host", Kind: provider.FieldURL, Optional: true, Help: "https://api.plane.so"},
			{Key: "token", Label: "API token", Kind: provider.FieldSecret},
		},
		Auth: []string{"token"},
		CLI: &provider.VendorCLI{
			Binary: "plane-cli", TokenEnv: "PLANE_API_KEY", HostEnv: "PLANE_HOST", HostField: "host",
			DefaultHost: "https://api.plane.so", AccountEnv: "PLANE_WORKSPACE", ProjectEnv: "PLANE_PROJECT",
			ManagedEnv: "PLANE_MANAGED_BY", LockedFlags: []string{"--api-key", "-k", "--host", "--workspace", "-w"},
			DeniedCommands: [][]string{{"auth", "login"}, {"auth", "logout"}, {"auth", "workspace", "add"},
				{"auth", "workspace", "remove"}, {"config", "set"}, {"listen"}, {"serve"}},
			MinVersion: "0.2.2", ProjectFlags: []string{"--project", "-p"}, SkillCommand: []string{"skill"},
			Release: &provider.VendorRelease{TrebiEntry: "plane"},
		},
	}
}
