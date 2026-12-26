package providertest

import "github.com/oversire/cli/internal/checks/checkstest"

// FakeCI is the in-memory CI of internal/checks/checkstest.
type FakeCI = checkstest.FakeCI

func NewFakeCI() *FakeCI { return checkstest.NewFakeCI() }
