// Package etcdregistry stores service instances as JSON under renewable etcd v3 leases.
package etcdregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
)

type config struct {
	name, ns     string
	ttl, timeout time.Duration
	logger       *slog.Logger
	client       *clientv3.Client
	sdk          clientv3.Config
}

// Option configures an etcd Registry.
type Option func(*config) error

func option(valid bool, field string, apply func(*config)) Option {
	return contract.CheckedOption(valid, "etcdregistry: invalid "+field, apply)
}

func segment(s string) bool {
	return strings.TrimSpace(s) != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\x00")
}

// WithName sets the component name reported to host.Host.
func WithName(name string) Option {
	return option(strings.TrimSpace(name) != "", "name", func(c *config) { c.name = name })
}

// WithNamespace isolates registrations under /ggo/services/<ns>/.
func WithNamespace(ns string) Option {
	return option(segment(ns), "namespace", func(c *config) { c.ns = ns })
}

// WithLeaseTTL sets the renewable lease duration (minimum 2s).
func WithLeaseTTL(d time.Duration) Option {
	return option(d >= 2*time.Second, "lease TTL", func(c *config) { c.ttl = d })
}

// WithInitTimeout bounds dial, read, grant, put, and revoke operations.
func WithInitTimeout(d time.Duration) Option {
	return option(d > 0, "init timeout", func(c *config) { c.timeout = d })
}

// WithLogger sets the structured logger for lease recovery and malformed entries.
func WithLogger(l *slog.Logger) Option {
	return option(l != nil, "logger", func(c *config) { c.logger = l })
}

// WithEndpoints configures etcd cluster endpoints when not using WithClient.
func WithEndpoints(eps ...string) Option {
	valid := len(eps) > 0 && !slices.ContainsFunc(eps, func(s string) bool { return strings.TrimSpace(s) == "" })
	return option(valid, "endpoints", func(c *config) { c.sdk.Endpoints = slices.Clone(eps) })
}

// WithClient borrows cl. Its owner remains responsible for closing the connection.
func WithClient(cl *clientv3.Client) Option {
	valid := cl != nil && cl.KV != nil && cl.Lease != nil && cl.Watcher != nil
	return option(valid, "client", func(c *config) { c.client = cl })
}

// WithClientConfig supplies full etcd clientv3.Config including non-empty Endpoints.
func WithClientConfig(cfg clientv3.Config) Option {
	return func(c *config) error {
		c.sdk = cfg
		return WithEndpoints(cfg.Endpoints...)(c)
	}
}

// Registry owns one lease per (service, instance ID) in its configured namespace.
type Registry struct {
	cfg       config
	life      context.Context
	stop      context.CancelFunc
	mu        sync.Mutex
	entries   map[string]*registration
	leaseWG   sync.WaitGroup
	watchWG   sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

type registration struct {
	cancel   context.CancelFunc
	done     chan struct{}
	failed   atomic.Bool
	shutdown context.Context // guarded by Registry.mu
	err      error           // read after done
}

// New constructs a validated etcd Registry.
func New(opts ...Option) (*Registry, error) {
	cfg := config{
		name:    "etcd-registry",
		ns:      "default",
		ttl:     10 * time.Second,
		timeout: 5 * time.Second,
		logger:  slog.Default(),
	}
	if err := contract.ApplyOptions(&cfg, opts, "etcdregistry: nil option"); err != nil {
		return nil, err
	}
	if cfg.client != nil && len(cfg.sdk.Endpoints) > 0 {
		return nil, errors.New("etcdregistry: injected client conflicts with endpoints")
	}
	if cfg.client == nil {
		if len(cfg.sdk.Endpoints) == 0 {
			return nil, errors.New("etcdregistry: either client or endpoints is required")
		}
		if cfg.sdk.DialTimeout <= 0 {
			cfg.sdk.DialTimeout = cfg.timeout
		}
		cl, err := clientv3.New(cfg.sdk)
		if err != nil {
			return nil, fmt.Errorf("etcdregistry: new client: %w", err)
		}
		cfg.client = cl
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Registry{
		cfg:     cfg,
		life:    ctx,
		stop:    cancel,
		entries: make(map[string]*registration),
	}, nil
}

// Name returns the configured component name.
func (r *Registry) Name() string { return r.cfg.name }

// Client returns the underlying etcd clientv3.Client.
func (r *Registry) Client() *clientv3.Client { return r.cfg.client }

// OnStart verifies etcd connectivity via Health.
func (r *Registry) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("etcdregistry: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.Health(ctx)
}

// Health checks lease health and performs a bounded read probe.
func (r *Registry) Health(ctx context.Context) error {
	if ctx == nil {
		return errors.New("etcdregistry: nil context")
	}
	if err := r.life.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	for key, e := range r.entries {
		if e.failed.Load() {
			r.mu.Unlock()
			return fmt.Errorf("etcdregistry: lease unavailable for %s", key)
		}
	}
	r.mu.Unlock()
	probe, cancel := context.WithTimeout(ctx, r.cfg.timeout)
	defer cancel()
	_, err := r.Client().Get(probe, r.prefix(""), clientv3.WithLimit(1))
	return err
}

func (r *Registry) prefix(service string) string {
	return "/ggo/services/" + r.cfg.ns + "/" + service + "/"
}

// Register stores inst under a dedicated renewable etcd lease.
func (r *Registry) Register(ctx context.Context, inst spi.ServiceInstance) error {
	if ctx == nil {
		return errors.New("etcdregistry: nil context")
	}
	if !segment(inst.Name) || !segment(inst.ID) || len(inst.Endpoints) == 0 {
		return errors.New("etcdregistry: service, ID and endpoints required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(inst)
	if err != nil {
		return fmt.Errorf("etcdregistry: encode instance: %w", err)
	}
	key := r.prefix(inst.Name) + inst.ID
	r.mu.Lock()
	if r.life.Err() != nil || r.entries[key] != nil {
		r.mu.Unlock()
		return errors.New("etcdregistry: stopped or duplicate registration")
	}
	run, cancel := context.WithCancel(r.life)
	e := &registration{cancel: cancel, done: make(chan struct{})}
	r.entries[key] = e
	r.mu.Unlock()
	id, ch, err := r.attach(ctx, run, key, string(data))
	if err != nil {
		r.finish(key, e, id)
		return errors.Join(err, e.err)
	}
	r.leaseWG.Go(func() {
		defer func() {
			if rec := recover(); rec != nil {
				r.cfg.logger.ErrorContext(run, "etcd lease supervisor panic", "key", key, "panic", rec)
			}
		}()
		r.maintain(run, key, string(data), e, id, ch)
	})
	return nil
}

// Only the Grant/Put exchange is bounded by rpcCtx (and init timeout).
// KeepAlive uses lifeCtx so it outlives the caller's Register RPC context.
func (r *Registry) attach(
	rpcCtx, lifeCtx context.Context,
	key, value string,
) (clientv3.LeaseID, <-chan *clientv3.LeaseKeepAliveResponse, error) {
	init, cancel := context.WithTimeout(rpcCtx, r.cfg.timeout)
	defer cancel()
	grant, err := r.Client().Grant(init, int64(math.Ceil(r.cfg.ttl.Seconds())))
	if err != nil {
		return 0, nil, fmt.Errorf("etcdregistry: grant: %w", err)
	}
	if _, err = r.Client().Put(init, key, value, clientv3.WithLease(grant.ID)); err != nil {
		return grant.ID, nil, fmt.Errorf("etcdregistry: put: %w", err)
	}
	ch, err := r.Client().KeepAlive(lifeCtx, grant.ID)
	if err != nil {
		return grant.ID, nil, fmt.Errorf("etcdregistry: keep alive: %w", err)
	}
	return grant.ID, ch, nil
}

func (r *Registry) maintain(
	ctx context.Context,
	key, value string,
	e *registration,
	id clientv3.LeaseID,
	ch <-chan *clientv3.LeaseKeepAliveResponse,
) {
	defer func() {
		if rec := recover(); rec != nil {
			r.cfg.logger.ErrorContext(ctx, "etcd lease panic", "key", key, "panic", rec)
		}
		r.finish(key, e, id)
	}()
	delay := 50 * time.Millisecond
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if ok && msg != nil && msg.TTL > 0 {
				failures = 0
				delay = 50 * time.Millisecond
				e.failed.Store(false)
				continue
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			next, renew, err := r.attach(ctx, ctx, key, value)
			if err == nil {
				id, ch = next, renew
				e.failed.Store(false)
				break
			}
			if next != 0 {
				err = errors.Join(err, r.revoke(ctx, next))
			}
			if ctx.Err() != nil {
				return
			}
			failures++
			if failures >= 3 {
				e.failed.Store(true)
			}
			r.cfg.logger.WarnContext(ctx, "etcd lease recovery failed", "key", key, "error", err)
			delay = min(2*time.Second, delay*2)
		}
	}
}

func (r *Registry) revoke(ctx context.Context, id clientv3.LeaseID) error {
	if id == 0 {
		return nil
	}
	if ctx == nil {
		return errors.New("etcdregistry: nil context")
	}
	revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.cfg.timeout)
	defer cancel()
	_, err := r.Client().Revoke(revoke, id)
	if errors.Is(err, rpctypes.ErrLeaseNotFound) {
		return nil
	}
	return err
}

func (r *Registry) finish(key string, e *registration, id clientv3.LeaseID) {
	e.cancel()
	r.mu.Lock()
	shutdown := e.shutdown
	r.mu.Unlock()
	if shutdown == nil {
		shutdown = context.Background()
	}
	e.err = r.revoke(shutdown, id)
	r.mu.Lock()
	delete(r.entries, key)
	close(e.done)
	r.mu.Unlock()
}

func (e *registration) wait(ctx context.Context) error {
	if e == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.done:
		return e.err
	}
}

// Deregister cancels local maintenance for inst and revokes its lease, or
// deletes the stale key directly when inst is not owned by this handle.
func (r *Registry) Deregister(ctx context.Context, inst spi.ServiceInstance) error {
	if ctx == nil {
		return errors.New("etcdregistry: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !segment(inst.Name) || !segment(inst.ID) {
		return errors.New("etcdregistry: service and ID required")
	}
	key := r.prefix(inst.Name) + inst.ID
	r.mu.Lock()
	e := r.entries[key]
	if e != nil {
		e.shutdown = ctx
		e.cancel()
	}
	r.mu.Unlock()
	if e != nil {
		return e.wait(ctx)
	}
	delCtx, cancel := context.WithTimeout(ctx, r.cfg.timeout)
	defer cancel()
	if _, err := r.Client().Delete(delCtx, key); err != nil {
		return fmt.Errorf("etcdregistry: delete %s: %w", key, err)
	}
	return nil
}

// OnStop revokes active registrations, waits for watchers, and closes owned clients.
func (r *Registry) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("etcdregistry: nil context")
	}
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.stop()
		pending := make([]*registration, 0, len(r.entries))
		for _, e := range r.entries {
			e.shutdown = ctx
			e.cancel()
			pending = append(pending, e)
		}
		r.mu.Unlock()
		for _, e := range pending {
			r.closeErr = errors.Join(r.closeErr, e.wait(ctx))
		}
		watchDone := make(chan struct{})
		var doneWG sync.WaitGroup
		doneWG.Go(func() {
			defer close(watchDone)
			defer func() {
				if rec := recover(); rec != nil {
					r.cfg.logger.ErrorContext(context.WithoutCancel(ctx), "etcd watch wait panic", "panic", rec)
				}
			}()
			r.watchWG.Wait()
		})
		select {
		case <-watchDone:
		case <-ctx.Done():
			r.closeErr = errors.Join(r.closeErr, ctx.Err())
		}
		if len(r.cfg.sdk.Endpoints) > 0 {
			r.closeErr = errors.Join(r.closeErr, r.Client().Close())
		}
	})
	return r.closeErr
}

func (r *Registry) read(ctx context.Context, prefix string) ([]spi.ServiceInstance, int64, error) {
	if err := r.life.Err(); err != nil {
		return nil, 0, err
	}
	read, cancel := context.WithTimeout(ctx, r.cfg.timeout)
	defer cancel()
	resp, err := r.Client().Get(read, prefix, clientv3.WithPrefix())
	if err != nil {
		return nil, 0, fmt.Errorf("etcdregistry: read: %w", err)
	}
	instances := make([]spi.ServiceInstance, 0, len(resp.Kvs))
	for _, pair := range resp.Kvs {
		var inst spi.ServiceInstance
		if err := json.Unmarshal(pair.Value, &inst); err != nil {
			r.cfg.logger.WarnContext(ctx, "etcdregistry: skipping malformed instance entry",
				"key", string(pair.Key), "error", err)
			continue
		}
		if !segment(inst.ID) || r.prefix(inst.Name) != prefix || string(pair.Key) != prefix+inst.ID {
			r.cfg.logger.WarnContext(ctx, "etcdregistry: skipping inconsistent instance entry",
				"key", string(pair.Key))
			continue
		}
		instances = append(instances, inst)
	}
	return instances, resp.Header.GetRevision(), nil
}

// Instances returns all valid service instances registered for service.
func (r *Registry) Instances(ctx context.Context, service string) ([]spi.ServiceInstance, error) {
	if ctx == nil {
		return nil, errors.New("etcdregistry: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !segment(service) {
		return nil, errors.New("etcdregistry: invalid service")
	}
	rows, _, err := r.read(ctx, r.prefix(service))
	return rows, err
}
