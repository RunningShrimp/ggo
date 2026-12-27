module github.com/RunningShrimp/ggo/contrib/resilience/redis

go 1.26.0

toolchain go1.27.5

require (
	github.com/RunningShrimp/ggo/core v0.6.0-rc.2
	github.com/redis/go-redis/v9 v9.24.1
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/RunningShrimp/ggo/core => ../../../core
