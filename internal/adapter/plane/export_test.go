package plane

import "github.com/oversire/cli/internal/vendors"

// GateHTTP gives the tests the gate of each call with limits of their own.
func GateHTTP(g *vendors.Gate, base HTTP) HTTP { return gatedHTTP{g, base} }
