// Package nacosconfig adapts github.com/nacos-group/nacos-sdk-go/v2 to
// core/spi.ConfigSource and core/host.Component with bounded init timeout,
// subscribe-then-re-read ordering, and monotonic snapshot validation.
package nacosconfig

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

const (
	defaultName        = "nacos-config"
	defaultGroup       = "DEFAULT_GROUP"
	defaultInitTimeout = 5 * time.Second
)

var (
	_ spi.ConfigSource = (*Source)(nil)
	_ host.Component   = (*Source)(nil)
	_ host.Starter     = (*Source)(nil)
	_ host.Stopper     = (*Source)(nil)
)

// ConfigClient is the minimal Nacos config client contract satisfied by
// github.com/nacos-group/nacos-sdk-go/v2/clients/config_client.IConfigClient.
type ConfigClient interface {
	GetConfig(param vo.ConfigParam) (string, error)
	ListenConfig(param vo.ConfigParam) error
	CancelListenConfig(param vo.ConfigParam) error
	CloseClient()
}

type configClient = ConfigClient

// Option configures a Nacos ConfigSource.
type Option func(*config) error

type config struct {
	name          string
	dataID        string
	group         string
	namespace     string
	format        spi.ConfigFormat
	serverConfigs []constant.ServerConfig
	clientConfig  *constant.ClientConfig
	initTimeout   time.Duration
	validator     func(data []byte) error
	versionParser func(data []byte) (int64, error)
	onError       func(error)
	client        configClient
	clientFactory func() (configClient, error)
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("nacosconfig: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithDataID(dataID string) Option {
	return func(c *config) error {
		if dataID == "" {
			return errors.New("nacosconfig: dataID must be non-empty")
		}
		c.dataID = dataID
		return nil
	}
}

func WithGroup(group string) Option {
	return func(c *config) error {
		if group == "" {
			return errors.New("nacosconfig: group must be non-empty")
		}
		c.group = group
		return nil
	}
}

func WithNamespace(ns string) Option {
	return func(c *config) error {
		c.namespace = ns
		return nil
	}
}

func WithFormat(f spi.ConfigFormat) Option {
	return func(c *config) error {
		c.format = f
		return nil
	}
}

func WithServerConfigs(cfgs []constant.ServerConfig) Option {
	return func(c *config) error {
		if len(cfgs) == 0 {
			return errors.New("nacosconfig: serverConfigs must be non-empty")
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
			return errors.New("nacosconfig: init timeout must be positive")
		}
		c.initTimeout = d
		return nil
	}
}

func WithValidator(fn func(data []byte) error) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("nacosconfig: validator must not be nil")
		}
		c.validator = fn
		return nil
	}
}

func WithVersionParser(fn func(data []byte) (int64, error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("nacosconfig: version parser must not be nil")
		}
		c.versionParser = fn
		return nil
	}
}

func WithOnError(fn func(error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("nacosconfig: onError callback must not be nil")
		}
		c.onError = fn
		return nil
	}
}

// WithClient injects a custom ConfigClient (for instrumentation or protocol drills).
func WithClient(cl ConfigClient) Option {
	return withClient(cl)
}

func withClient(cl configClient) Option {
	return func(c *config) error {
		if cl == nil {
			return errors.New("nacosconfig: client must not be nil")
		}
		c.client = cl
		return nil
	}
}

func withClientFactory(fn func() (configClient, error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("nacosconfig: client factory must not be nil")
		}
		c.clientFactory = fn
		return nil
	}
}

// Source implements spi.ConfigSource backed by Nacos config center.
type Source struct {
	cfg config

	mu         sync.Mutex
	client     configClient
	listening  bool
	stopped    bool
	cancelSub  context.CancelFunc
	hasSnap    bool
	lastSnap   spi.ConfigEvent
	lastVer    int64
	lastDigest string
	seq        uint64
}

// New constructs a validated Nacos ConfigSource.
func New(opts ...Option) (*Source, error) {
	cfg := config{
		name:        defaultName,
		group:       defaultGroup,
		format:      spi.FormatJSON,
		initTimeout: defaultInitTimeout,
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("nacosconfig: nil option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	if cfg.dataID == "" {
		return nil, errors.New("nacosconfig: dataID is required")
	}
	return &Source{cfg: cfg, client: cfg.client}, nil
}

func (s *Source) Name() string { return s.cfg.name }

func (s *Source) OnStart(ctx context.Context) error {
	_, err := s.ensureClient(ctx)
	return err
}

func (s *Source) OnStop(_ context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	cancelSub := s.cancelSub
	s.cancelSub = nil
	wasListening := s.listening
	s.listening = false
	cl := s.client
	s.mu.Unlock()

	if cancelSub != nil {
		cancelSub()
	}
	var err error
	if cl != nil {
		if wasListening {
			if cErr := cl.CancelListenConfig(s.baseParam()); cErr != nil {
				err = fmt.Errorf("nacosconfig: cancel listen: %w", cErr)
			}
		}
		cl.CloseClient()
	}
	return err
}

func (s *Source) Load(ctx context.Context) (spi.ConfigEvent, error) {
	cl, err := s.ensureClient(ctx)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	raw, err := cl.GetConfig(s.baseParam())
	if err != nil {
		return spi.ConfigEvent{}, fmt.Errorf("nacosconfig: get config %s/%s: %w", s.cfg.group, s.cfg.dataID, err)
	}
	ev, accepted, accErr := s.accept([]byte(raw))
	if accepted {
		return ev, nil
	}
	s.mu.Lock()
	has := s.hasSnap
	prev := s.lastSnap
	s.mu.Unlock()
	if has {
		if accErr != nil {
			s.reportError(accErr)
		}
		return prev, nil
	}
	if accErr != nil {
		return spi.ConfigEvent{}, accErr
	}
	return prev, nil
}

// Watch subscribes to Nacos changes first and then re-reads the current config
// to close the listen/read race gap.
func (s *Source) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	cl, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	watchCtx, cancel := context.WithCancel(ctx)
	out := make(chan spi.ConfigEvent, 8)
	var sendMu sync.Mutex
	closed := false

	emit := func(ev spi.ConfigEvent) {
		sendMu.Lock()
		defer sendMu.Unlock()
		if closed {
			return
		}
		select {
		case out <- ev:
		case <-watchCtx.Done():
		}
	}

	param := s.baseParam()
	param.OnChange = func(_, _, _, data string) {
		ev, ok, accErr := s.accept([]byte(data))
		if accErr != nil {
			s.reportError(accErr)
			return
		}
		if ok {
			emit(ev)
		}
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		cancel()
		return nil, errors.New("nacosconfig: source stopped")
	}
	s.cancelSub = cancel
	s.mu.Unlock()

	if err := cl.ListenConfig(param); err != nil {
		cancel()
		return nil, fmt.Errorf("nacosconfig: listen config %s/%s: %w", s.cfg.group, s.cfg.dataID, err)
	}
	s.mu.Lock()
	s.listening = true
	s.mu.Unlock()

	// Re-read immediately AFTER registering listener to close the race gap.
	raw, err := cl.GetConfig(s.baseParam())
	if err == nil {
		ev, ok, accErr := s.accept([]byte(raw))
		if accErr != nil {
			s.reportError(accErr)
		} else if ok {
			emit(ev)
		}
	} else {
		s.reportError(fmt.Errorf("nacosconfig: initial re-read %s/%s: %w", s.cfg.group, s.cfg.dataID, err))
	}

	go func() {
		<-watchCtx.Done()
		s.mu.Lock()
		wasListening := s.listening && !s.stopped
		if wasListening {
			s.listening = false
		}
		s.mu.Unlock()
		if wasListening {
			_ = cl.CancelListenConfig(s.baseParam())
		}
		sendMu.Lock()
		closed = true
		close(out)
		sendMu.Unlock()
	}()

	return out, nil
}

func (s *Source) accept(data []byte) (spi.ConfigEvent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(data) == 0 && s.hasSnap {
		return spi.ConfigEvent{}, false, errors.New("nacosconfig: rejected empty update after versioned snapshot")
	}
	sum := md5.Sum(data)
	digest := hex.EncodeToString(sum[:])

	var ver int64
	if s.cfg.versionParser != nil {
		parsed, err := s.cfg.versionParser(data)
		if err != nil {
			return spi.ConfigEvent{}, false, fmt.Errorf("nacosconfig: parse version: %w", err)
		}
		if s.hasSnap && parsed < s.lastVer {
			return spi.ConfigEvent{}, false, fmt.Errorf("nacosconfig: rejected out-of-order version %d < %d", parsed, s.lastVer)
		}
		if s.hasSnap && parsed == s.lastVer {
			if digest == s.lastDigest {
				return s.lastSnap, false, nil
			}
			return spi.ConfigEvent{}, false, fmt.Errorf("nacosconfig: rejected conflicting payload for version %d", parsed)
		}
		ver = parsed
	} else if s.hasSnap && digest == s.lastDigest {
		return s.lastSnap, false, nil
	}

	if s.cfg.validator != nil {
		if err := s.cfg.validator(data); err != nil {
			return spi.ConfigEvent{}, false, fmt.Errorf("nacosconfig: invalid snapshot retained previous: %w", err)
		}
	}

	s.seq++
	verLabel := fmt.Sprintf("%d", s.seq)
	if s.cfg.versionParser != nil {
		verLabel = fmt.Sprintf("%d", ver)
		s.lastVer = ver
	}
	ev := spi.ConfigEvent{
		Data:    append([]byte(nil), data...),
		Format:  s.cfg.format,
		Version: verLabel,
	}
	s.hasSnap = true
	s.lastSnap = ev
	s.lastDigest = digest
	return ev, true, nil
}

func (s *Source) baseParam() vo.ConfigParam {
	return vo.ConfigParam{
		DataId: s.cfg.dataID,
		Group:  s.cfg.group,
	}
}

func (s *Source) reportError(err error) {
	if s.cfg.onError != nil && err != nil {
		s.cfg.onError(err)
	}
}

func (s *Source) ensureClient(ctx context.Context) (configClient, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, errors.New("nacosconfig: source stopped")
	}
	if s.client != nil {
		cl := s.client
		s.mu.Unlock()
		return cl, nil
	}
	factory := s.cfg.clientFactory
	s.mu.Unlock()

	if factory == nil {
		factory = func() (configClient, error) {
			cc := constant.ClientConfig{
				NamespaceId:         s.cfg.namespace,
				TimeoutMs:           uint64(s.cfg.initTimeout.Milliseconds()),
				NotLoadCacheAtStart: true,
			}
			if s.cfg.clientConfig != nil {
				cc = *s.cfg.clientConfig
				if cc.NamespaceId == "" {
					cc.NamespaceId = s.cfg.namespace
				}
			}
			return clients.NewConfigClient(vo.NacosClientParam{
				ClientConfig:  &cc,
				ServerConfigs: s.cfg.serverConfigs,
			})
		}
	}

	initCtx, cancel := context.WithTimeout(ctx, s.cfg.initTimeout)
	defer cancel()

	type result struct {
		cl  configClient
		err error
	}
	ch := make(chan result, 1)
	var resMu sync.Mutex
	abandoned := false
	go func() {
		cl, err := factory()
		resMu.Lock()
		if abandoned {
			resMu.Unlock()
			if cl != nil {
				cl.CloseClient()
			}
			return
		}
		ch <- result{cl: cl, err: err}
		resMu.Unlock()
	}()

	select {
	case <-initCtx.Done():
		resMu.Lock()
		abandoned = true
		var drained result
		select {
		case drained = <-ch:
		default:
		}
		resMu.Unlock()
		if drained.cl != nil {
			drained.cl.CloseClient()
		}
		return nil, fmt.Errorf("nacosconfig: init timeout after %s: %w", s.cfg.initTimeout, initCtx.Err())
	case res := <-ch:
		if res.err != nil {
			return nil, fmt.Errorf("nacosconfig: create client: %w", res.err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.stopped {
			if res.cl != nil {
				res.cl.CloseClient()
			}
			return nil, errors.New("nacosconfig: source stopped during init")
		}
		if s.client != nil {
			if res.cl != nil {
				res.cl.CloseClient()
			}
			return s.client, nil
		}
		s.client = res.cl
		return res.cl, nil
	}
}
