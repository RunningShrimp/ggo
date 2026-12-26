// Package corpdemo demonstrates the enterprise internal SDK Extension/Bundle pattern:
// typed redactable configuration, functional options returning error, and host.Component
// lifecycle integration without leaking into domain/ or app/ packages (enforced by GGO001).
package corpdemo

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/kit/config"
)

// Config holds typed settings for the demo internal corporate SDK.
type Config struct {
	Endpoint string        `json:"endpoint" default:"https://corp.internal.example"`
	Token    string        `json:"token" secret:"true"`
	Timeout  time.Duration `json:"timeout" default:"2s"`
}

// Option configures Client construction (GGO008).
type Option func(*Config) error

func WithEndpoint(v string) Option {
	return func(c *Config) error {
		if v == "" {
			return errors.New("corpdemo: endpoint must be non-empty")
		}
		c.Endpoint = v
		return nil
	}
}

func WithToken(v string) Option {
	return func(c *Config) error {
		if len(v) < 8 {
			return errors.New("corpdemo: token must be >= 8 characters")
		}
		c.Token = v
		return nil
	}
}

func WithTimeout(d time.Duration) Option {
	return func(c *Config) error {
		if d <= 0 {
			return errors.New("corpdemo: timeout must be positive")
		}
		c.Timeout = d
		return nil
	}
}

// Client is a host-managed enterprise SDK bundle.
type Client struct {
	cfg     Config
	healthy atomic.Bool
}

var (
	_ host.Component     = (*Client)(nil)
	_ host.Starter       = (*Client)(nil)
	_ host.Stopper       = (*Client)(nil)
	_ host.HealthChecker = (*Client)(nil)
)

// New validates configuration and constructs a Client bundle.
func New(opts ...Option) (*Client, error) {
	c := Config{Endpoint: "https://corp.internal.example", Timeout: 2 * time.Second}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("corpdemo: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if c.Token == "" {
		return nil, errors.New("corpdemo: token is required")
	}
	return &Client{cfg: c}, nil
}

func (c *Client) Name() string { return "corpdemo-sdk" }

func (c *Client) OnStart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.healthy.Store(true)
	return nil
}

func (c *Client) OnStop(ctx context.Context) error {
	c.healthy.Store(false)
	return ctx.Err()
}

func (c *Client) Health(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.healthy.Load() {
		return errors.New("corpdemo: client not started")
	}
	return nil
}

// RedactedConfig returns a secret-redacted snapshot safe for structured logging.
func (c *Client) RedactedConfig() map[string]any {
	return config.Redact(&c.cfg)
}
