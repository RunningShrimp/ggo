// Package order exercises GGO001 alone: importing another module's
// implementation package must be flagged, the contract import must not.
package order

import (
	"ggo/internal/modules/user/contract"
	bad "ggo/internal/modules/user/service" // want `module order imports implementation package of module user`
	"ggo/internal/platform"
)

// Use touches every import so the fixture type-checks.
func Use() {
	_ = contract.Ready()
	_ = bad.Ping()
	_ = platform.Connect()
}
