module github.com/RunningShrimp/ggo/contrib/auth/oidc

go 1.26.0

toolchain go1.27.5

require (
	github.com/RunningShrimp/ggo/core v0.6.0-rc.2
	github.com/golang-jwt/jwt/v5 v5.4.0
)

replace github.com/RunningShrimp/ggo/core => ../../../core
