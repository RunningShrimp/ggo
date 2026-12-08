// Package service is the implementation package of module user — importing
// it from another module must trip GGO001.
package service

import "ggo/internal/modules/user/contract"

// Ping exercises the contract import so the fixture type-checks.
func Ping() bool { return contract.Ready() }
