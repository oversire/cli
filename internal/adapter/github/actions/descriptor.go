// Package actions is the adapter of GitHub Actions.
package actions

import (
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/vendors"
)

// Descriptor tells what GitHub Actions is.
func Descriptor(env github.Env) vendors.Descriptor {
	return vendors.Descriptor{
		ID: "github-actions", Layer: vendors.LayerCI, Name: "GitHub Actions",
		Fields: []vendors.Field{
			{Key: "owner", Label: "Owner", Kind: vendors.FieldText, Help: "A user or an org."},
			{Key: "repos", Label: "Repos", Kind: vendors.FieldText, Help: "owner/repo, comma separated"},
			{Key: "token", Label: "Token", Kind: vendors.FieldSecret, Optional: true, Help: "Empty uses gh auth."},
		},
		Auth: []string{"cli:gh", "token"},
		Make: func(a vendors.Account) (vendors.Adapter, error) { return New(a, env), nil },
	}
}
