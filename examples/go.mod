module github.com/RunningShrimp/ggo/examples

go 1.26.0

toolchain go1.27.5

require (
	github.com/RunningShrimp/ggo/contrib/auth/oidc v0.0.0-00010101000000-000000000000
	github.com/RunningShrimp/ggo/contrib/obs/otel v0.0.0
	github.com/RunningShrimp/ggo/contrib/obs/prom v0.0.0
	github.com/RunningShrimp/ggo/contrib/transport/grpc v0.0.0
	github.com/RunningShrimp/ggo/core v0.0.0
	github.com/RunningShrimp/ggo/kit v0.0.0
	github.com/RunningShrimp/ggo/testkit v0.0.0
	github.com/golang-jwt/jwt/v5 v5.4.0
	github.com/prometheus/client_golang v1.25.0
	golang.org/x/crypto v0.60.0
	google.golang.org/grpc v1.86.0
	modernc.org/sqlite v1.34.5
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v0.1.9 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260921155816-b14227669459 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	modernc.org/libc v1.55.3 // indirect
	modernc.org/mathutil v1.6.0 // indirect
	modernc.org/memory v1.8.0 // indirect
)

replace (
	github.com/RunningShrimp/ggo/contrib/auth/oidc => ../contrib/auth/oidc
	github.com/RunningShrimp/ggo/contrib/obs/otel => ../contrib/obs/otel
	github.com/RunningShrimp/ggo/contrib/obs/prom => ../contrib/obs/prom
	github.com/RunningShrimp/ggo/contrib/transport/grpc => ../contrib/transport/grpc
	github.com/RunningShrimp/ggo/core => ../core
	github.com/RunningShrimp/ggo/kit => ../kit
	github.com/RunningShrimp/ggo/testkit => ../testkit
)
