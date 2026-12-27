package host

import (
	"context"
	"errors"
	"strings"
)

type Suite []Option

func WithSuite(s Suite) Option {
	return func(h *Host) error { return apply(h, s) }
}

func apply[T any, O ~func(*T) error](dst *T, opts []O) error {
	for _, opt := range opts {
		if opt == nil {
			return errors.New("host: nil option")
		}
		if err := opt(dst); err != nil {
			return err
		}
	}
	return nil
}

// FuncComponent attaches optional lifecycle hooks to a named resource.
type FuncComponent struct {
	name                string
	start, stop, health func(context.Context) error
}
type FuncComponentOption func(*FuncComponent) error

func WithFuncName(name string) FuncComponentOption {
	return func(c *FuncComponent) error { c.name = name; return nil }
}
func WithOnStart(fn func(context.Context) error) FuncComponentOption {
	return func(c *FuncComponent) error { c.start = fn; return nil }
}
func WithOnStop(fn func(context.Context) error) FuncComponentOption {
	return func(c *FuncComponent) error { c.stop = fn; return nil }
}
func WithHealth(fn func(context.Context) error) FuncComponentOption {
	return func(c *FuncComponent) error { c.health = fn; return nil }
}
func noop(context.Context) error { return nil }
func NewFuncComponent(opts ...FuncComponentOption) (*FuncComponent, error) {
	c := &FuncComponent{start: noop, stop: noop, health: noop}
	if err := apply(c, opts); err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.name) == "" || c.start == nil || c.stop == nil || c.health == nil {
		return nil, errors.New("host: component requires name and non-nil hooks")
	}
	return c, nil
}
func (c *FuncComponent) Name() string                      { return c.name }
func (c *FuncComponent) OnStart(ctx context.Context) error { return c.start(ctx) }
func (c *FuncComponent) OnStop(ctx context.Context) error  { return c.stop(ctx) }
func (c *FuncComponent) Health(ctx context.Context) error  { return c.health(ctx) }
