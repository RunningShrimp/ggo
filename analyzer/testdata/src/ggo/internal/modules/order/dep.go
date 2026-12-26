package order

import (
	"ggo/internal/modules/user/contract"
	v2 "ggo/internal/modules/user/contract/v2"
	secret "ggo/internal/modules/user/hidden/secret/contract" // want `module order imports implementation package of module user`
	bad "ggo/internal/modules/user/service"                   // want `module order imports implementation package of module user`
	"ggo/internal/platform"
)

func Use() {
	_ = contract.Ready()
	_ = v2.Ready()
	_ = secret.Secret()
	_ = bad.Ping()
	_ = platform.Connect()
}
