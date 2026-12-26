// Package bigtimer is the Big Timer adapter.
package bigtimer

import (
	"net/url"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const vendorID = "bigtimer" // never changes: it is in the config and the event ids

// Descriptor tells what Big Timer is and how to make its adapter.
func Descriptor(env provider.Env) provider.Descriptor {
	return provider.Descriptor{
		ID:    vendorID,
		Layer: provider.LayerTracker,
		Name:  "Big Timer",
		Auth:  []string{"token"},
		Fields: []provider.Field{
			{Key: "server", Label: "Server URL", Kind: provider.FieldURL, Help: "The address of the Big Timer server."},
			{Key: "token", Label: "API token", Kind: provider.FieldSecret, Help: "A btk_ token with write scope."},
		},
		CLI: &provider.VendorCLI{
			Binary:      "big-timer-cli",
			TokenEnv:    "BIGTIMER_TOKEN",
			HostEnv:     "BIGTIMER_SERVER",
			HostField:   "server",
			ManagedEnv:  "BIGTIMER_MANAGED_BY",
			LockedFlags: []string{"--server", "-s", "--token", "-t"},
			DeniedCommands: [][]string{
				{"auth", "login"}, {"auth", "logout"}, {"auth", "join"}, {"auth", "rotate"},
				{"token", "create"}, {"sync", "stream"},
			},
			MinVersion:   "1.0.12",
			SkillCommand: []string{"skill"},
			Release: &provider.VendorRelease{
				GitHubRepo: "Big-Time-Data/big-timer-releases",
				TagPrefix:  "cli-v",
				Asset:      "big-timer-cli_{version}_{os}_{arch}.tar.gz",
			},
		},
		Make: func(a provider.Account) (provider.Provider, error) { return newTracker(a, env) },
	}
}

func newTracker(a provider.Account, env provider.Env) (provider.Provider, error) {
	u, err := url.Parse(strings.TrimSpace(a.Values["server"]))
	if err != nil || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, provider.Vendor("bad_server_url", "The server URL is not valid.")
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && !strings.HasSuffix(host, ".local") {
		return nil, provider.Vendor("bad_server_url", "A server that is not local needs an https URL.")
	}
	if a.Token == "" {
		return nil, &provider.Error{Kind: provider.ErrUnauthorized}
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return &tracker{
		c:       &client{base: strings.TrimRight(u.String(), "/"), token: a.Token, http: env.HTTP, now: env.Now},
		account: wire.AccountID{Provider: vendorID, ID: strings.TrimSuffix(strings.ToLower(u.Host), ":")},

		prefixes: map[string]string{}, issues: map[string]knownIssue{}, epicIDs: map[string]string{},
		commentIssues: map[string]string{}, links: map[string][2]string{}, touched: map[string]time.Time{},
	}, nil
}
