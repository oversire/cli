package provider

import (
	"fmt"
	"slices"

	"github.com/oversire/cli/internal/vendors"
)

type (
	Layer         = vendors.Layer
	Field         = vendors.Field
	Account       = vendors.Account
	Descriptor    = vendors.Descriptor
	VendorCLI     = vendors.VendorCLI
	VendorRelease = vendors.VendorRelease
	Registry      = vendors.Registry
)

const (
	LayerTracker  = vendors.LayerTracker
	LayerCodeHost = vendors.LayerCodeHost
	LayerCI       = vendors.LayerCI

	AuthBuiltin    = vendors.AuthBuiltin
	BuiltinID      = vendors.BuiltinID
	BuiltinAccount = vendors.BuiltinAccount

	FieldText   = vendors.FieldText
	FieldSecret = vendors.FieldSecret
	FieldURL    = vendors.FieldURL
)

// NewRegistry makes the registry. Each Make also checks that the adapter has the interface of its layer. It panics on
// a repeated id.
func NewRegistry(ds ...Descriptor) *Registry {
	ds = slices.Clone(ds)
	for i, d := range ds {
		if d.Make != nil {
			ds[i].Make = layered(d)
		}
	}
	return vendors.NewRegistry(ds...)
}

func layered(d Descriptor) func(Account) (Provider, error) {
	return func(a Account) (Provider, error) {
		p, err := d.Make(a)
		if err != nil {
			return nil, err
		}
		var ok bool
		switch d.Layer {
		case LayerTracker:
			ok = is[Tracker](p)
		case LayerCodeHost:
			ok = is[CodeHost](p)
		case LayerCI:
			ok = is[CIProvider](p)
		}
		if !ok {
			return nil, fmt.Errorf("The adapter of %s does not have the layer %q.", d.Name, d.Layer)
		}
		return p, nil
	}
}
