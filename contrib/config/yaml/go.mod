module github.com/RunningShrimp/ggo/contrib/config/yaml

go 1.26.0

toolchain go1.27.5

require (
	github.com/RunningShrimp/ggo/core v0.6.0-rc.2
	gopkg.in/yaml.v3 v3.0.1
)

replace github.com/RunningShrimp/ggo/core => ../../../core
