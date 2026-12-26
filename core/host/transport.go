// Package host implements the 6-phase process lifecycle kernel, transport roles,
// shared-deadline shutdown, and unified health probing.
package host

import (
	"context"
	"reflect"
)

// Component is a lifecycle-managed dependency with no routing responsibility.
type Component interface{ Name() string }

// Starter is optionally implemented for startup initialization.
type Starter interface {
	OnStart(ctx context.Context) error
}

// Stopper is optionally implemented for graceful teardown.
type Stopper interface {
	OnStop(ctx context.Context) error
}

// HealthChecker is optionally implemented for readiness probing.
type HealthChecker interface {
	Health(ctx context.Context) error
}

// TransportRole classifies a Transport for ordered draining during shutdown.
type TransportRole uint8

const (
	RoleUnknown TransportRole = iota
	RoleEntry                 // External ingress (HTTP, gRPC, Connect)
	RoleWorker                // Background workers (jobs pool, MQ consumer)
	RoleAdmin                 // Internal admin plane (metrics, readyz, pprof)
)

func (r TransportRole) String() string {
	switch r {
	case RoleEntry:
		return "entry"
	case RoleWorker:
		return "worker"
	case RoleAdmin:
		return "admin"
	default:
		return "unknown"
	}
}

// EndpointAddr describes a bound listener address returned from Transport.Bind.
type EndpointAddr struct {
	Protocol string
	Addr     string
	Metadata map[string]string
}

// Transport represents a network listener or background worker loop managed by Host.
type Transport interface {
	Component
	Role() TransportRole
	Bind(ctx context.Context) (EndpointAddr, error)
	Serve(ctx context.Context) error
	Drain(ctx context.Context) error
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}
