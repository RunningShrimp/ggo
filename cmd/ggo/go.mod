module github.com/RunningShrimp/ggo/cmd/ggo

go 1.26.0

toolchain go1.27.5

require github.com/RunningShrimp/ggo/analyzer v0.0.0

require (
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
)

replace github.com/RunningShrimp/ggo/analyzer => ../../analyzer
