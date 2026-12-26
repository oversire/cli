// Package github is the adapter of the GitHub code host. It uses the login of the gh CLI.
package github

import (
	"github.com/oversire/cli/internal/vendors"
)

// Descriptor tells what GitHub is.
func Descriptor(env Env) vendors.Descriptor {
	return vendors.Descriptor{
		ID: "github", Layer: vendors.LayerCodeHost, Name: "GitHub",
		Fields: []vendors.Field{
			{Key: "owner", Label: "Owner", Kind: vendors.FieldText, Help: "A user or an org."},
			{Key: "repos", Label: "Repos", Kind: vendors.FieldText, Optional: true, Help: "owner/repo, comma separated"},
		},
		Auth: []string{"cli:gh"},
		CLI: &vendors.VendorCLI{
			Binary: "gh",
			PassEnv: []string{"SHELL", "GH_TOKEN", "GITHUB_TOKEN", "GH_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
				"GNUPGHOME", "SSH_AUTH_SOCK", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"},
			LockedFlags: []string{"--watch"},
			DeniedCommands: [][]string{{"auth"}, {"config", "set"}, {"extension"}, {"alias", "set"}, {"run", "watch"},
				{"codespace", "ssh"}, {"skill"}},
			Release: &vendors.VendorRelease{Homebrew: "gh"},
		},
		Make: func(a vendors.Account) (vendors.Adapter, error) { return New(a, env), nil },
	}
}
