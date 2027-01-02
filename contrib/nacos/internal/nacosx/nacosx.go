// Package nacosx provides shared client configuration and singleflight lifecycle
// helpers for the Nacos config and registry adapters.
package nacosx

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
)

// Client is the minimal teardown contract satisfied by Nacos SDK clients.
type Client interface {
	CloseClient()
}

// TimeoutMs converts d to milliseconds, clamping sub-millisecond durations to 1.
func TimeoutMs(d time.Duration) uint64 {
	if ms := d.Milliseconds(); ms >= 1 {
		return uint64(ms)
	}
	return 1
}

// DefaultClientConfig builds a Nacos ClientConfig with safe temporary CacheDir
// and LogDir defaults.
func DefaultClientConfig(
	namespace string,
	initTimeout time.Duration,
	override *constant.ClientConfig,
) constant.ClientConfig {
	cc := constant.ClientConfig{
		NamespaceId:         namespace,
		TimeoutMs:           TimeoutMs(initTimeout),
		NotLoadCacheAtStart: true,
	}
	if override != nil {
		cc = *override
		if cc.NamespaceId == "" {
			cc.NamespaceId = namespace
		}
	}
	if cc.CacheDir == "" {
		cc.CacheDir = filepath.Join(os.TempDir(), "ggo-nacos", "cache")
	}
	if cc.LogDir == "" {
		cc.LogDir = filepath.Join(os.TempDir(), "ggo-nacos", "log")
	}
	return cc
}

type initJob[C Client] struct {
	done    chan struct{}
	cl      C
	err     error
	waiters int
}

// ClientInit manages lazy singleflight initialization and ownership-aware cleanup
// for a Nacos SDK client. It shares the owner's mutex, WaitGroup, and stopped flag
// so Stop/Wait never races with background initialization workers.
type ClientInit[C Client] struct {
	prefix      string
	initTimeout time.Duration
	mu          *sync.Mutex
	workers     *sync.WaitGroup
	stopped     *bool
	factory     func() (C, error)
	client      C
	hasClient   bool
	owned       bool
	job         *initJob[C]
}

// NewClientInit constructs a ClientInit bound to the owner's lifecycle state.
func NewClientInit[C Client](
	prefix string,
	initTimeout time.Duration,
	mu *sync.Mutex,
	workers *sync.WaitGroup,
	stopped *bool,
	injected C,
	factory func() (C, error),
) *ClientInit[C] {
	return &ClientInit[C]{
		prefix:      prefix,
		initTimeout: initTimeout,
		mu:          mu,
		workers:     workers,
		stopped:     stopped,
		factory:     factory,
		client:      injected,
		hasClient:   !contract.IsNil(injected),
	}
}

// Ensure returns the active client, starting a singleflight factory call if needed.
func (c *ClientInit[C]) Ensure(ctx context.Context) (C, error) {
	var zero C
	if ctx == nil {
		return zero, fmt.Errorf("%s: nil context", c.prefix)
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	c.mu.Lock()
	if *c.stopped {
		c.mu.Unlock()
		return zero, fmt.Errorf("%s: stopped", c.prefix)
	}
	if c.hasClient {
		cl := c.client
		c.mu.Unlock()
		return cl, nil
	}
	job := c.job
	if job == nil {
		job = &initJob[C]{done: make(chan struct{}), waiters: 1}
		c.job = job
		c.workers.Go(func() {
			defer func() {
				if recover() != nil {
					slog.Error(c.prefix + ": client init worker panicked")
					c.mu.Lock()
					if c.job == job {
						c.job = nil
					}
					if job.err == nil && !c.hasClient {
						job.err = fmt.Errorf("%s: client factory or cleanup panic", c.prefix)
					}
					select {
					case <-job.done:
					default:
						close(job.done)
					}
					c.mu.Unlock()
				}
			}()
			c.run(job)
		})
		c.mu.Unlock()
	} else {
		job.waiters++
		c.mu.Unlock()
	}

	initCtx, cancel := context.WithTimeout(ctx, c.initTimeout)
	defer cancel()
	select {
	case <-job.done:
		if job.err != nil {
			return zero, fmt.Errorf("%s: create client: %w", c.prefix, job.err)
		}
		return job.cl, nil
	case <-initCtx.Done():
		c.mu.Lock()
		job.waiters--
		c.mu.Unlock()
		return zero, fmt.Errorf("%s: init timeout after %s: %w", c.prefix, c.initTimeout, initCtx.Err())
	}
}

// CloseOwned closes the client only if it was created by this ClientInit's factory.
// Callers must wait for all in-flight client operations before calling CloseOwned.
func (c *ClientInit[C]) CloseOwned() {
	c.mu.Lock()
	var cl C
	shouldClose := c.owned && c.hasClient
	if shouldClose {
		cl = c.client
		c.owned = false
	}
	c.mu.Unlock()
	if shouldClose {
		cl.CloseClient()
	}
}

func (c *ClientInit[C]) run(job *initJob[C]) {
	var cl C
	var err error
	func() {
		defer func() {
			if recover() != nil {
				err = fmt.Errorf("%s: client factory or cleanup panic", c.prefix)
			}
		}()
		cl, err = c.factory()
	}()
	var closeLate C
	hasLate := false
	c.mu.Lock()
	c.job = nil
	switch {
	case err != nil:
		job.err = err
	case contract.IsNil(cl):
		job.err = fmt.Errorf("%s: client factory returned nil client", c.prefix)
	case *c.stopped:
		closeLate, hasLate = cl, true
		job.err = fmt.Errorf("%s: stopped during init", c.prefix)
	case job.waiters == 0:
		closeLate, hasLate = cl, true
		job.err = fmt.Errorf("%s: init abandoned", c.prefix)
	case c.hasClient:
		closeLate, hasLate = cl, true
		job.cl = c.client
	default:
		c.client = cl
		c.hasClient = true
		c.owned = true
		job.cl = cl
	}
	close(job.done)
	c.mu.Unlock()
	if hasLate {
		func() {
			defer func() {
				if recover() != nil {
					slog.Error(c.prefix + ": abandoned client cleanup failed")
				}
			}()
			closeLate.CloseClient()
		}()
	}
}
