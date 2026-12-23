// Package actions is the adapter of GitHub Actions.
package actions

import "github.com/oversire/cli/provider"

// Descriptor tells what GitHub Actions is.
func Descriptor() provider.Descriptor {
	return provider.Descriptor{
		ID: "github-actions", Layer: provider.LayerCI, Name: "GitHub Actions",
		Fields: []provider.Field{
			{Key: "owner", Label: "Owner", Kind: provider.FieldText, Help: "A user or an org."},
			{Key: "repos", Label: "Repos", Kind: provider.FieldText, Help: "owner/repo, comma separated"},
			{Key: "token", Label: "Token", Kind: provider.FieldSecret, Optional: true, Help: "Empty uses gh auth."},
		},
		Auth: []string{"cli:gh", "token"},
		Make: func(a provider.Account, env provider.Env) (provider.Provider, error) { return New(a, env), nil },
	}
}
