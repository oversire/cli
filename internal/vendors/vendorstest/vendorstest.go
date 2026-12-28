// Package vendorstest holds the fakes for the tests of the vendor accounts.
package vendorstest

import (
	"context"
	"errors"
)

// Vault is the secret store of the machine, in memory.
type Vault struct {
	Values map[string]string
	Fail   error // the answer of Set
}

func NewVault() *Vault { return &Vault{Values: map[string]string{}} }

func (v *Vault) Set(_ context.Context, account, value string) error {
	if v.Fail != nil {
		return v.Fail
	}
	v.Values[account] = value
	return nil
}

func (v *Vault) Get(_ context.Context, account string) (string, error) {
	if s, ok := v.Values[account]; ok {
		return s, nil
	}
	return "", errors.New("no value")
}

func (v *Vault) Delete(_ context.Context, account string) { delete(v.Values, account) }
