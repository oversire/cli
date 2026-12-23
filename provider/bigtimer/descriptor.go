// Package bigtimer is the adapter of the Big Timer tracker.
package bigtimer

import "github.com/oversire/cli/provider"

// Descriptor tells what Big Timer is. Do not change the id after a release.
func Descriptor() provider.Descriptor {
	return provider.Descriptor{
		ID: "bigtimer", Layer: provider.LayerTracker, Name: "Big Timer",
		Fields: []provider.Field{
			{Key: "server", Label: "Server URL", Kind: provider.FieldURL, Help: "The address of the Big Timer server."},
			{Key: "token", Label: "API token", Kind: provider.FieldSecret, Help: "A btk_ token with write scope."},
		},
		Auth: []string{"token"},
		CLI: &provider.VendorCLI{
			Binary: "big-timer-cli", TokenEnv: "BIGTIMER_TOKEN", HostEnv: "BIGTIMER_SERVER", HostField: "server",
			ManagedEnv: "BIGTIMER_MANAGED_BY", LockedFlags: []string{"--server", "-s", "--token", "-t"},
			DeniedCommands: [][]string{{"auth", "login"}, {"auth", "logout"}, {"auth", "join"}, {"auth", "rotate"},
				{"token", "create"}, {"sync", "stream"}},
			MinVersion: "1.0.12", SkillCommand: []string{"skill"},
			Release: &provider.VendorRelease{GitHubRepo: "Big-Time-Data/big-timer-releases", TagPrefix: "cli-v",
				Asset: "big-timer-cli_{version}_{os}_{arch}.tar.gz"},
		},
	}
}
