package spi

import "context"

// ServiceInstance represents a registered service endpoint across registries
// such as Nacos, Consul, or Kubernetes.
type ServiceInstance struct {
	ID        string
	Name      string
	Namespace string
	Group     string
	Cluster   string
	Version   string
	Endpoints []string // e.g. "http://10.0.0.1:8080", "grpc://10.0.0.1:9090"
	Weight    float64
	Ephemeral bool
	Metadata  map[string]string
}

// Registry registers and deregisters the current service instance.
type Registry interface {
	Register(ctx context.Context, inst ServiceInstance) error
	Deregister(ctx context.Context, inst ServiceInstance) error
}

// Watcher delivers updated instance snapshots until Stop is called.
type Watcher interface {
	Next() ([]ServiceInstance, error)
	Stop() error
}

// Discovery resolves and watches downstream service instances.
type Discovery interface {
	Instances(ctx context.Context, service string) ([]ServiceInstance, error)
	Watch(ctx context.Context, service string) (Watcher, error)
}
