// Package github is the adapter of the GitHub code host. It uses the login of the gh CLI.
package github

import "github.com/oversire/cli/provider"

// Descriptor tells what GitHub is.
func Descriptor() provider.Descriptor {
	return provider.Descriptor{
		ID: "github", Layer: provider.LayerCodeHost, Name: "GitHub",
		Fields: []provider.Field{
			{Key: "owner", Label: "Owner", Kind: provider.FieldText, Help: "A user or an org."},
			{Key: "repos", Label: "Repos", Kind: provider.FieldText, Optional: true, Help: "owner/repo, comma separated"},
			{Key: "token", Label: "Token", Kind: provider.FieldSecret, Optional: true, Help: "Empty uses gh auth."},
		},
		Auth: []string{"cli:gh", "token"},
		CLI: &provider.VendorCLI{
			Binary: "gh",
			PassEnv: []string{"SHELL", "GH_TOKEN", "GITHUB_TOKEN", "GH_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
				"GNUPGHOME", "SSH_AUTH_SOCK", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"},
			LockedFlags: []string{"--watch"},
			DeniedCommands: [][]string{{"auth"}, {"config", "set"}, {"extension"}, {"alias", "set"}, {"run", "watch"},
				{"codespace", "ssh"}, {"skill"}},
			Release: &provider.VendorRelease{Homebrew: "gh"},
		},
	}
}
