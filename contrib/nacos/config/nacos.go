// Package nacosconfig adapts github.com/nacos-group/nacos-sdk-go/v2 to
// core/spi.ConfigSource and core/host.Component with bounded init timeout,
// subscribe-then-re-read ordering, and monotonic snapshot validation.
package nacosconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/contrib/nacos/internal/nacosx"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

const (
	defaultName              = "nacos-config"
	defaultGroup             = "DEFAULT_GROUP"
	defaultInitTimeout       = 5 * time.Second
	defaultMaxBytes    int64 = 4 << 20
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
	maxBytes      int64
	validator     func(data []byte) error
	versionParser func(data []byte) (int64, error)
	onError       func(error)
	client        configClient
	clientFactory func() (configClient, error)
}

// WithName overrides the component name reported to host.Host.
func WithName(name string) Option {
	return contract.CheckedOption(name != "", "nacosconfig: name must be non-empty", func(c *config) { c.name = name })
}

// WithDataID sets the Nacos configuration dataId.
func WithDataID(dataID string) Option {
	return contract.CheckedOption(dataID != "", "nacosconfig: dataID must be non-empty", func(c *config) {
		c.dataID = dataID
	})
}

// WithGroup sets the Nacos configuration group.
func WithGroup(group string) Option {
	return contract.CheckedOption(group != "", "nacosconfig: group must be non-empty", func(c *config) {
		c.group = group
	})
}

// WithNamespace sets the Nacos namespace ID.
func WithNamespace(ns string) Option {
	return contract.CheckedOption(true, "", func(c *config) { c.namespace = ns })
}

// WithFormat configures the expected configuration format (FormatJSON or FormatYAML).
func WithFormat(f spi.ConfigFormat) Option {
	return func(c *config) error {
		if f != spi.FormatJSON && f != spi.FormatYAML {
			return fmt.Errorf("nacosconfig: unsupported config format %d", f)
		}
		c.format = f
		return nil
	}
}

// WithServerConfigs sets the Nacos server cluster endpoints.
func WithServerConfigs(cfgs []constant.ServerConfig) Option {
	return contract.CheckedOption(len(cfgs) > 0, "nacosconfig: serverConfigs must be non-empty", func(c *config) {
		c.serverConfigs = append([]constant.ServerConfig(nil), cfgs...)
	})
}

// WithClientConfig supplies a custom Nacos SDK ClientConfig.
func WithClientConfig(cfg constant.ClientConfig) Option {
	return contract.CheckedOption(true, "", func(c *config) {
		cp := cfg
		c.clientConfig = &cp
	})
}

// WithInitTimeout bounds Nacos client initialization.
func WithInitTimeout(d time.Duration) Option {
	return contract.CheckedOption(d > 0, "nacosconfig: init timeout must be positive", func(c *config) {
		c.initTimeout = d
	})
}

// WithMaxBytes bounds the maximum config payload size accepted from Nacos.
func WithMaxBytes(n int64) Option {
	return contract.CheckedOption(n > 0, "nacosconfig: max bytes must be positive", func(c *config) {
		c.maxBytes = n
	})
}

// WithValidator installs a snapshot validation function; invalid updates are rejected.
func WithValidator(fn func(data []byte) error) Option {
	return contract.CheckedOption(fn != nil, "nacosconfig: validator must not be nil", func(c *config) {
		c.validator = fn
	})
}

// WithVersionParser extracts a monotonic integer version from each snapshot.
func WithVersionParser(fn func(data []byte) (int64, error)) Option {
	return contract.CheckedOption(fn != nil, "nacosconfig: version parser must not be nil", func(c *config) {
		c.versionParser = fn
	})
}

// WithOnError registers a callback invoked on rejected snapshots or reload errors.
func WithOnError(fn func(error)) Option {
	return contract.CheckedOption(fn != nil, "nacosconfig: onError callback must not be nil", func(c *config) {
		c.onError = fn
	})
}

// WithClient injects a custom ConfigClient (for instrumentation or protocol drills).
func WithClient(cl ConfigClient) Option {
	return withClient(cl)
}

func withClient(cl configClient) Option {
	return contract.CheckedOption(!contract.IsNil(cl), "nacosconfig: client must not be nil", func(c *config) {
		c.client = cl
	})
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
	workers    sync.WaitGroup
	stopWG     sync.WaitGroup
	stopDone   chan struct{}
	stopErr    error
	cfg        config
	mu         sync.Mutex
	clients    *nacosx.ClientInit[configClient]
	watchErr   error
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
		maxBytes:    defaultMaxBytes,
		onError:     func(err error) { slog.Error("nacosconfig: reload failed", "error", err) },
	}
	if err := contract.ApplyOptions(&cfg, opts, "nacosconfig: nil option"); err != nil {
		return nil, err
	}
	if cfg.dataID == "" {
		return nil, errors.New("nacosconfig: dataID is required")
	}
	if cfg.format != spi.FormatJSON && cfg.format != spi.FormatYAML {
		return nil, fmt.Errorf("nacosconfig: unsupported config format %d", cfg.format)
	}
	if contract.IsNil(cfg.client) && cfg.clientFactory == nil && len(cfg.serverConfigs) == 0 {
		return nil, errors.New("nacosconfig: serverConfigs or client is required")
	}
	src := &Source{cfg: cfg, stopDone: make(chan struct{})}
	factory := cfg.clientFactory
	if factory == nil {
		factory = func() (configClient, error) {
			cc := nacosx.DefaultClientConfig(cfg.namespace, cfg.initTimeout, cfg.clientConfig)
			return clients.NewConfigClient(vo.NacosClientParam{
				ClientConfig:  &cc,
				ServerConfigs: cfg.serverConfigs,
			})
		}
	}
	src.clients = nacosx.NewClientInit(
		"nacosconfig", cfg.initTimeout, &src.mu, &src.workers, &src.stopped, cfg.client, factory,
	)
	return src, nil
}

// Name returns the configured source name.
func (s *Source) Name() string { return s.cfg.name }

// OnStart eagerly initializes the Nacos config client.
func (s *Source) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nacosconfig: OnStart requires non-nil context")
	}
	_, err := s.clients.Ensure(ctx)
	return err
}

// OnStop cancels active listeners, waits for workers, and closes only clients created by this Source.
func (s *Source) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("nacosconfig: OnStop requires non-nil context")
	}
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		cancelSub := s.cancelSub
		s.mu.Unlock()
		if cancelSub != nil {
			cancelSub()
		}
		s.stopWG.Go(func() {
			defer close(s.stopDone)
			defer func() {
				if recover() != nil {
					s.stopErr = errors.Join(s.stopErr, errors.New("nacosconfig: shutdown panic"))
				}
			}()
			s.workers.Wait()
			s.mu.Lock()
			s.stopErr = s.watchErr
			s.mu.Unlock()
			s.clients.CloseOwned()
		})
	} else {
		s.mu.Unlock()
	}
	select {
	case <-s.stopDone:
		return s.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Source) beginOp() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	s.workers.Add(1)
	return true
}

// Load fetches and validates the current configuration snapshot from Nacos.
func (s *Source) Load(ctx context.Context) (spi.ConfigEvent, error) {
	if ctx == nil {
		return spi.ConfigEvent{}, errors.New("nacosconfig: Load requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return spi.ConfigEvent{}, err
	}
	cl, err := s.clients.Ensure(ctx)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	if !s.beginOp() {
		return spi.ConfigEvent{}, errors.New("nacosconfig: source stopped")
	}
	defer s.workers.Done()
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
	if ctx == nil {
		return nil, errors.New("nacosconfig: Watch requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cl, err := s.clients.Ensure(ctx)
	if err != nil {
		return nil, err
	}
	watchCtx, cancel := context.WithCancel(ctx)
	out := make(chan spi.ConfigEvent, 1)
	var sendMu sync.Mutex
	closed := false

	// Coalesce to the latest snapshot without blocking the Nacos SDK dispatcher thread.
	emit := func(ev spi.ConfigEvent) {
		sendMu.Lock()
		defer sendMu.Unlock()
		if closed {
			return
		}
		select {
		case out <- ev:
		default:
			select {
			case <-out:
			default:
			}
			select {
			case out <- ev:
			default:
			}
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
	if s.stopped || s.cancelSub != nil {
		s.mu.Unlock()
		cancel()
		return nil, errors.New("nacosconfig: stopped or already watching")
	}
	s.cancelSub = cancel
	s.workers.Add(1)
	s.mu.Unlock()
	defer s.workers.Done()
	if err := cl.ListenConfig(param); err != nil {
		cancel()
		s.mu.Lock()
		s.cancelSub = nil
		s.mu.Unlock()
		return nil, fmt.Errorf("nacosconfig: listen config %s/%s: %w", s.cfg.group, s.cfg.dataID, err)
	}

	var watchErr error
	s.workers.Go(func() {
		defer func() {
			if recover() != nil {
				watchErr = errors.New("nacosconfig: cancel listen panic")
			}
			s.mu.Lock()
			s.watchErr = errors.Join(s.watchErr, watchErr)
			s.cancelSub = nil
			s.mu.Unlock()
			sendMu.Lock()
			closed = true
			close(out)
			sendMu.Unlock()
		}()
		<-watchCtx.Done()
		if err := cl.CancelListenConfig(s.baseParam()); err != nil {
			watchErr = fmt.Errorf("nacosconfig: cancel listen: %w", err)
		}
	})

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

	return out, nil
}

func (s *Source) accept(data []byte) (event spi.ConfigEvent, accepted bool, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("nacosconfig: snapshot callback panic")
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()

	if int64(len(data)) > s.cfg.maxBytes {
		return spi.ConfigEvent{}, false, fmt.Errorf("nacosconfig: payload exceeds max size %d", s.cfg.maxBytes)
	}
	if len(data) == 0 && s.hasSnap {
		return spi.ConfigEvent{}, false, errors.New("nacosconfig: rejected empty update after versioned snapshot")
	}
	sum := sha256.Sum256(data)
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
		defer func() {
			if recover() != nil {
				slog.Error("nacosconfig: error callback panicked")
			}
		}()
		s.cfg.onError(err)
	}
}
