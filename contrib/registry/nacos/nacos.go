// Package nacosregistry adapts github.com/nacos-group/nacos-sdk-go/v2 to
// core/spi.Registry, core/spi.Discovery, and core/host.Component with
// Spring Cloud Alibaba metadata alignment.
package nacosregistry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

const (
	defaultName        = "nacos-registry"
	defaultGroup       = "DEFAULT_GROUP"
	defaultCluster     = "DEFAULT"
	defaultInitTimeout = 5 * time.Second
)

var (
	_ spi.Registry       = (*Registry)(nil)
	_ spi.Discovery      = (*Registry)(nil)
	_ host.Component     = (*Registry)(nil)
	_ host.Starter       = (*Registry)(nil)
	_ host.Stopper       = (*Registry)(nil)
	_ host.HealthChecker = (*Registry)(nil)
)

// NamingClient is the minimal Nacos naming client contract satisfied by
// github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client.INamingClient.
type NamingClient interface {
	RegisterInstance(param vo.RegisterInstanceParam) (bool, error)
	DeregisterInstance(param vo.DeregisterInstanceParam) (bool, error)
	SelectInstances(param vo.SelectInstancesParam) ([]model.Instance, error)
	Subscribe(param *vo.SubscribeParam) error
	Unsubscribe(param *vo.SubscribeParam) error
	CloseClient()
}

type namingClient = NamingClient

// Option configures a Nacos Registry/Discovery adapter.
type Option func(*config) error

type config struct {
	perProtocol   bool
	name          string
	namespace     string
	group         string
	cluster       string
	serverConfigs []constant.ServerConfig
	clientConfig  *constant.ClientConfig
	initTimeout   time.Duration
	client        namingClient
	clientFactory func() (namingClient, error)
}

// WithRegisterPerProtocolService registers each endpoint as <service>-<protocol>.
// By default HTTP clients see a single primary instance with all endpoint URIs in metadata.
func WithRegisterPerProtocolService(enabled bool) Option {
	return func(c *config) error {
		c.perProtocol = enabled
		return nil
	}
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("nacosregistry: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithNamespace(ns string) Option {
	return func(c *config) error {
		c.namespace = ns
		return nil
	}
}

func WithGroup(group string) Option {
	return func(c *config) error {
		if group == "" {
			return errors.New("nacosregistry: group must be non-empty")
		}
		c.group = group
		return nil
	}
}

func WithCluster(cluster string) Option {
	return func(c *config) error {
		if cluster == "" {
			return errors.New("nacosregistry: cluster must be non-empty")
		}
		c.cluster = cluster
		return nil
	}
}

func WithServerConfigs(cfgs []constant.ServerConfig) Option {
	return func(c *config) error {
		if len(cfgs) == 0 {
			return errors.New("nacosregistry: serverConfigs must be non-empty")
		}
		c.serverConfigs = append([]constant.ServerConfig(nil), cfgs...)
		return nil
	}
}

func WithClientConfig(cfg constant.ClientConfig) Option {
	return func(c *config) error {
		cp := cfg
		c.clientConfig = &cp
		return nil
	}
}

func WithInitTimeout(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return errors.New("nacosregistry: init timeout must be positive")
		}
		c.initTimeout = d
		return nil
	}
}

// WithClient injects a custom NamingClient (for instrumentation or protocol drills).
func WithClient(cl NamingClient) Option {
	return withClient(cl)
}

func withClient(cl namingClient) Option {
	return func(c *config) error {
		if cl == nil {
			return errors.New("nacosregistry: client must not be nil")
		}
		c.client = cl
		return nil
	}
}

func withClientFactory(fn func() (namingClient, error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("nacosregistry: client factory must not be nil")
		}
		c.clientFactory = fn
		return nil
	}
}

// Registry implements spi.Registry, spi.Discovery, and host.Component.
type Registry struct {
	workers     sync.WaitGroup
	stopDone    chan struct{}
	stopErr     error
	cfg         config
	life        context.Context
	stop        context.CancelFunc
	mu          sync.Mutex
	client      namingClient
	ownedClient bool
	initCall    *initFlight
	stopped     bool
	watchers    map[*nacosWatcher]struct{}
}

type initFlight struct {
	done chan struct{}
	cl   namingClient
	err  error
}

// New constructs a validated Nacos Registry/Discovery adapter.
func New(opts ...Option) (*Registry, error) {
	cfg := config{
		name:        defaultName,
		group:       defaultGroup,
		cluster:     defaultCluster,
		initTimeout: defaultInitTimeout,
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("nacosregistry: nil option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	life, stop := context.WithCancel(context.Background())
	return &Registry{
		cfg:      cfg,
		life:     life,
		stop:     stop,
		client:   cfg.client,
		stopDone: make(chan struct{}),
		watchers: make(map[*nacosWatcher]struct{}),
	}, nil
}

// Name returns the configured component name.
func (r *Registry) Name() string { return r.cfg.name }

// OnStart ensures the Nacos naming client is initialized.
func (r *Registry) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nacosregistry: nil context")
	}
	_, err := r.ensureClient(ctx)
	return err
}

// Health verifies the registry is running and its naming client is initialized.
func (r *Registry) Health(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nacosregistry: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return errors.New("nacosregistry: registry stopped")
	}
	_, err := r.ensureClient(ctx)
	return err
}

// OnStop stops active watchers, waits for in-flight operations, and closes
// the naming client only if it was created by this Registry.
func (r *Registry) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nacosregistry: nil context")
	}
	r.mu.Lock()
	if !r.stopped {
		r.stopped = true
		r.stop()
		cl := r.client
		owned := r.ownedClient
		watchers := r.watchers
		r.watchers = nil
		go func() {
			defer close(r.stopDone)
			defer func() {
				if recover() != nil {
					r.stopErr = errors.Join(r.stopErr, errors.New("nacosregistry: shutdown panic"))
				}
			}()
			for w := range watchers {
				r.stopErr = errors.Join(r.stopErr, w.Stop())
			}
			r.workers.Wait()
			if owned && cl != nil {
				cl.CloseClient()
			}
		}()
	}
	r.mu.Unlock()
	select {
	case <-r.stopDone:
		return r.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Registry) beginOp() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}
	r.workers.Add(1)
	return true
}

func (r *Registry) Register(ctx context.Context, inst spi.ServiceInstance) error {
	if ctx == nil {
		return errors.New("nacosregistry: nil context")
	}
	params, err := buildRegisterParams(inst, r.cfg)
	if err != nil {
		return err
	}
	cl, err := r.ensureClient(ctx)
	if err != nil {
		return err
	}
	if !r.beginOp() {
		return errors.New("nacosregistry: registry stopped")
	}
	defer r.workers.Done()
	for i, p := range params {
		if err = ctx.Err(); err == nil {
			var ok bool
			ok, err = cl.RegisterInstance(p)
			if err == nil && !ok {
				err = errors.New("RegisterInstance returned false")
			}
		}
		if err != nil {
			// Cleanup must also run if cancellation interrupted registration.
			slices.Reverse(params[:i])
			return errors.Join(fmt.Errorf("nacosregistry: register %s: %w", p.ServiceName, err), deregister(cl, params[:i]))
		}
	}
	return nil
}

func (r *Registry) Deregister(ctx context.Context, inst spi.ServiceInstance) error {
	if ctx == nil {
		return errors.New("nacosregistry: nil context")
	}
	params, err := buildRegisterParams(inst, r.cfg)
	if err != nil {
		return err
	}
	cl, err := r.ensureClient(ctx)
	if err != nil {
		return err
	}
	if !r.beginOp() {
		return errors.New("nacosregistry: registry stopped")
	}
	defer r.workers.Done()
	return deregister(cl, params)
}

func deregister(cl namingClient, params []vo.RegisterInstanceParam) error {
	var errs []error
	for _, p := range params {
		ok, err := cl.DeregisterInstance(vo.DeregisterInstanceParam{
			Ip: p.Ip, Port: p.Port, ServiceName: p.ServiceName,
			GroupName: p.GroupName, Cluster: p.ClusterName, Ephemeral: p.Ephemeral,
		})
		if err == nil && !ok {
			err = errors.New("DeregisterInstance returned false")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("nacosregistry: deregister %s: %w", p.ServiceName, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Registry) Instances(ctx context.Context, service string) ([]spi.ServiceInstance, error) {
	if ctx == nil {
		return nil, errors.New("nacosregistry: nil context")
	}
	cl, err := r.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	if !r.beginOp() {
		return nil, errors.New("nacosregistry: registry stopped")
	}
	defer r.workers.Done()
	return r.selectInstances(cl, service)
}

func (r *Registry) selectInstances(cl namingClient, service string) ([]spi.ServiceInstance, error) {
	list, err := cl.SelectInstances(vo.SelectInstancesParam{
		ServiceName: service,
		GroupName:   r.cfg.group,
		HealthyOnly: true,
	})
	if err != nil {
		return nil, fmt.Errorf("nacosregistry: select instances %s: %w", service, err)
	}
	out := make([]spi.ServiceInstance, 0, len(list))
	for _, m := range list {
		out = append(out, convertInstance(m, r.cfg.group, r.cfg.namespace))
	}
	return out, nil
}

func isEmptyServiceErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "instance list is empty")
}

func (r *Registry) Watch(ctx context.Context, service string) (spi.Watcher, error) {
	if ctx == nil {
		return nil, errors.New("nacosregistry: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cl, err := r.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	if !r.beginOp() {
		return nil, errors.New("nacosregistry: registry stopped")
	}
	defer r.workers.Done()
	w := &nacosWatcher{
		r:       r,
		cl:      cl,
		service: service,
		ch:      make(chan []spi.ServiceInstance, 8),
		done:    make(chan struct{}),
	}
	w.param = &vo.SubscribeParam{
		ServiceName: service,
		GroupName:   r.cfg.group,
		SubscribeCallback: func(services []model.Instance, err error) {
			if err != nil {
				slog.WarnContext(ctx, "nacosregistry: subscribe callback error",
					"service", service, "group", r.cfg.group, "error", err)
				return
			}
			out := make([]spi.ServiceInstance, 0, len(services))
			for _, m := range services {
				if !m.Healthy || !m.Enable || m.Weight <= 0 {
					continue
				}
				out = append(out, convertInstance(m, r.cfg.group, r.cfg.namespace))
			}
			w.mu.Lock()
			w.pushed.Store(true)
			w.push(out)
			w.mu.Unlock()
		},
	}

	// Subscribe first, then re-read to eliminate the watch gap.
	if err := cl.Subscribe(w.param); err != nil {
		return nil, fmt.Errorf("nacosregistry: subscribe %s: %w", service, err)
	}
	if initial, err := r.selectInstances(cl, service); err == nil || isEmptyServiceErr(err) {
		if err != nil {
			initial = []spi.ServiceInstance{}
		}
		w.mu.Lock()
		if !w.pushed.Load() {
			w.push(initial)
		}
		w.mu.Unlock()
	}

	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil, errors.Join(errors.New("nacosregistry: stopped during watch"), w.Stop())
	}
	r.watchers[w] = struct{}{}
	r.workers.Go(func() {
		select {
		case <-ctx.Done():
			_ = w.Stop()
		case <-w.done:
		}
	})
	r.mu.Unlock()
	return w, nil
}

type nacosWatcher struct {
	r       *Registry
	cl      namingClient
	service string
	param   *vo.SubscribeParam
	ch      chan []spi.ServiceInstance
	done    chan struct{}
	mu      sync.Mutex
	pushed  atomic.Bool
	once    sync.Once
	stopErr error
}

func (w *nacosWatcher) push(insts []spi.ServiceInstance) {
	select {
	case <-w.done:
		return
	case w.ch <- insts:
	default:
		// Replace stale unread snapshot with latest.
		select {
		case <-w.ch:
		default:
		}
		select {
		case w.ch <- insts:
		case <-w.done:
		}
	}
}

func (w *nacosWatcher) Next() ([]spi.ServiceInstance, error) {
	select {
	case <-w.done:
		return nil, errors.New("nacosregistry: watcher stopped")
	default:
	}
	select {
	case <-w.done:
		return nil, errors.New("nacosregistry: watcher stopped")
	case insts := <-w.ch:
		return insts, nil
	}
}

func (w *nacosWatcher) Stop() error {
	w.once.Do(func() {
		defer func() {
			if w.r != nil {
				w.r.mu.Lock()
				delete(w.r.watchers, w)
				w.r.mu.Unlock()
			}
		}()
		defer func() {
			if recover() != nil {
				w.stopErr = fmt.Errorf("nacosregistry: unsubscribe %s panic", w.service)
			}
		}()
		close(w.done)
		if w.cl != nil && w.param != nil {
			if uErr := w.cl.Unsubscribe(w.param); uErr != nil {
				w.stopErr = fmt.Errorf("nacosregistry: unsubscribe %s: %w", w.service, uErr)
			}
		}
	})
	return w.stopErr
}

func buildRegisterParams(inst spi.ServiceInstance, defaults config) ([]vo.RegisterInstanceParam, error) {
	if inst.Name == "" {
		return nil, errors.New("nacosregistry: instance name is required")
	}
	raw := inst.Endpoints
	if proto := inst.Metadata["protocol"]; proto != "" {
		// Older publishers may supply bare host:port and name the protocol separately.
		raw = slices.Clone(raw)
		for i, addr := range raw {
			if !strings.Contains(addr, "://") {
				raw[i] = proto + "://" + addr
			}
		}
	}
	endpoints, err := parseAllEndpoints(raw)
	if err != nil {
		return nil, err
	}
	ns := inst.Namespace
	if ns == "" {
		ns = defaults.namespace
	}
	group := inst.Group
	if group == "" {
		group = defaults.group
	}
	cluster := inst.Cluster
	if cluster == "" {
		cluster = defaults.cluster
	}
	weight := inst.Weight
	if weight <= 0 {
		weight = 1.0
	}
	meta := make(map[string]string, len(inst.Metadata)+8)
	maps.Copy(meta, inst.Metadata)
	if _, ok := meta["preserved.register.source"]; !ok {
		meta["preserved.register.source"] = "GGO"
	}
	if inst.Version != "" {
		meta["version"] = inst.Version
	}
	if inst.ID != "" {
		meta["ggo.instance_id"] = inst.ID
	}
	meta["namespace"] = ns
	meta["group"] = group
	meta["cluster"] = cluster
	meta["weight"] = strconv.FormatFloat(weight, 'f', -1, 64)
	meta["ephemeral"] = strconv.FormatBool(inst.Ephemeral)

	primary := 0
	uris := make([]string, len(endpoints))
	for i, ep := range endpoints {
		uris[i] = ep.uri()
		if ep.proto == "grpc" {
			meta["grpc.port"] = strconv.FormatUint(ep.port, 10)
		}
		if (ep.proto == "http" || ep.proto == "https") &&
			endpoints[primary].proto != "http" && endpoints[primary].proto != "https" {
			primary = i
		}
	}
	meta["ggo.endpoints"] = strings.Join(uris, ",")
	if !defaults.perProtocol {
		endpoints = endpoints[primary : primary+1]
	}
	params := make([]vo.RegisterInstanceParam, len(endpoints))
	for i, ep := range endpoints {
		name := inst.Name
		if defaults.perProtocol {
			name += "-" + ep.proto
		}
		metadata := maps.Clone(meta)
		metadata["protocol"] = ep.proto
		params[i] = vo.RegisterInstanceParam{
			Ip: ep.ip, Port: ep.port, ServiceName: name, GroupName: group,
			ClusterName: cluster, Weight: weight, Enable: true, Healthy: true,
			Ephemeral: inst.Ephemeral, Metadata: metadata,
		}
	}
	return params, nil
}

func convertInstance(m model.Instance, defaultGroup, defaultNamespace string) spi.ServiceInstance {
	meta := make(map[string]string, len(m.Metadata))
	maps.Copy(meta, m.Metadata)
	proto := meta["protocol"]
	if proto == "" {
		proto = "http"
	}
	ns := meta["namespace"]
	if ns == "" {
		ns = defaultNamespace
	}
	group := meta["group"]
	if group == "" {
		group = defaultGroup
	}
	primary := parsedEndpoint{ip: m.Ip, port: m.Port, proto: proto}
	endpoints := []string{primary.uri()}
	if raw := meta["ggo.endpoints"]; raw != "" {
		uris := strings.Split(raw, ",")
		if parsed, err := parseAllEndpoints(uris); err == nil && slices.Contains(parsed, primary) {
			endpoints = uris
		}
	}
	return spi.ServiceInstance{
		ID:        cmp.Or(meta["ggo.instance_id"], m.InstanceId),
		Name:      m.ServiceName,
		Namespace: ns,
		Group:     group,
		Cluster:   m.ClusterName,
		Version:   meta["version"],
		Endpoints: endpoints,
		Weight:    m.Weight,
		Ephemeral: m.Ephemeral,
		Metadata:  meta,
	}
}

type parsedEndpoint struct {
	ip, proto string
	port      uint64
}

func (ep parsedEndpoint) uri() string {
	return ep.proto + "://" + net.JoinHostPort(ep.ip, strconv.FormatUint(ep.port, 10))
}

func parseAllEndpoints(endpoints []string) ([]parsedEndpoint, error) {
	if len(endpoints) == 0 {
		return nil, errors.New("nacosregistry: instance requires at least one endpoint")
	}
	parsed := make([]parsedEndpoint, 0, len(endpoints))
	seen := make(map[string]bool, len(endpoints))
	for i, raw := range endpoints {
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || strings.ContainsAny(raw, ",?#") {
			return nil, fmt.Errorf("nacosregistry: invalid endpoint at index %d", i)
		}
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, fmt.Errorf("nacosregistry: invalid port at index %d", i)
		}
		host := strings.ToLower(u.Hostname())
		if ip := net.ParseIP(host); ip != nil {
			host = ip.String()
		} else if strings.Contains(host, ":") {
			return nil, fmt.Errorf("nacosregistry: invalid host at index %d", i)
		}
		addr := net.JoinHostPort(host, strconv.FormatUint(port, 10))
		if seen[addr] {
			return nil, fmt.Errorf("nacosregistry: conflicting endpoint %s", addr)
		}
		seen[addr] = true
		parsed = append(parsed, parsedEndpoint{ip: host, port: port, proto: u.Scheme})
	}
	return parsed, nil
}

func timeoutMs(d time.Duration) uint64 {
	if ms := d.Milliseconds(); ms >= 1 {
		return uint64(ms)
	}
	return 1
}

func (r *Registry) ensureClient(ctx context.Context) (namingClient, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil, errors.New("nacosregistry: registry stopped")
	}
	if r.client != nil {
		cl := r.client
		r.mu.Unlock()
		return cl, nil
	}
	if r.initCall != nil {
		flight := r.initCall
		r.mu.Unlock()
		select {
		case <-flight.done:
			return flight.cl, flight.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	flight := &initFlight{done: make(chan struct{})}
	r.initCall = flight
	factory := r.cfg.clientFactory
	if factory == nil {
		factory = func() (namingClient, error) {
			cc := constant.ClientConfig{
				NamespaceId:         r.cfg.namespace,
				TimeoutMs:           timeoutMs(r.cfg.initTimeout),
				NotLoadCacheAtStart: true,
			}
			if r.cfg.clientConfig != nil {
				cc = *r.cfg.clientConfig
				if cc.NamespaceId == "" {
					cc.NamespaceId = r.cfg.namespace
				}
			}
			return clients.NewNamingClient(vo.NacosClientParam{
				ClientConfig:  &cc,
				ServerConfigs: r.cfg.serverConfigs,
			})
		}
	}
	// Reserve the init operation via r.workers.Go before Stop can begin waiting.
	r.workers.Go(func() {
		defer func() {
			if rec := recover(); rec != nil {
				err := fmt.Errorf("nacosregistry: client init panic: %v", rec)
				r.mu.Lock()
				if r.initCall == flight {
					r.initCall = nil
					flight.err = err
					close(flight.done)
				}
				r.mu.Unlock()
				slog.Error("nacosregistry: client init panic", "panic", rec)
			}
		}()
		initCtx, cancel := context.WithTimeout(r.life, r.cfg.initTimeout)
		defer cancel()

		type result struct {
			cl  namingClient
			err error
		}
		// An unbuffered handoff leaves the factory responsible for late clients.
		ch := make(chan result)
		r.workers.Go(func() {
			defer func() {
				if recover() != nil {
					err := errors.New("nacosregistry: client factory or cleanup panic")
					select {
					case ch <- result{err: err}:
					case <-initCtx.Done():
						slog.Error("nacosregistry: abandoned client cleanup failed", "error", err)
					}
				}
			}()
			cl, err := factory()
			select {
			case ch <- result{cl: cl, err: err}:
			case <-initCtx.Done():
				if cl != nil {
					cl.CloseClient()
				}
			}
		})

		var (
			cl  namingClient
			err error
		)
		select {
		case <-initCtx.Done():
			err = fmt.Errorf("nacosregistry: init timeout after %s: %w", r.cfg.initTimeout, initCtx.Err())
		case res := <-ch:
			if res.err != nil {
				err = fmt.Errorf("nacosregistry: create client: %w", res.err)
			} else {
				cl = res.cl
			}
		}

		var closeLate namingClient
		r.mu.Lock()
		r.initCall = nil
		if err == nil {
			if r.stopped {
				closeLate = cl
				cl = nil
				err = errors.New("nacosregistry: registry stopped during init")
			} else if r.client != nil {
				closeLate = cl
				cl = r.client
			} else {
				r.client = cl
				r.ownedClient = true
			}
		}
		flight.cl = cl
		flight.err = err
		close(flight.done)
		r.mu.Unlock()
		if closeLate != nil {
			closeLate.CloseClient()
		}
	})
	r.mu.Unlock()

	select {
	case <-flight.done:
		return flight.cl, flight.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
