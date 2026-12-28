package sentinelresilience

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/alibaba/sentinel-golang/core/flow"
)

func (l *Limiter) apply(e spi.ConfigEvent) error {
	if e.Format == spi.FormatYAML || !json.Valid(e.Data) {
		return errors.New("sentinel: expected a JSON rule array")
	}
	var rules []*flow.Rule
	d := json.NewDecoder(bytes.NewReader(e.Data))
	d.DisallowUnknownFields()
	if err := d.Decode(&rules); err != nil {
		return fmt.Errorf("sentinel: decode rules: %w", err)
	}
	return l.ReloadRules(rules)
}

func (l *Limiter) OnStart(ctx context.Context) error {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return errors.New("sentinel: stopped")
	}
	if l.cancel != nil || l.cfg.source == nil {
		l.mu.Unlock()
		return ctx.Err()
	}
	watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	l.cancel, l.done = cancel, done
	l.mu.Unlock()

	e, err := l.cfg.source.Load(ctx)
	if err == nil {
		err = l.apply(e)
	}
	var events <-chan spi.ConfigEvent
	if err == nil {
		stopInit := context.AfterFunc(ctx, cancel)
		events, err = l.cfg.source.Watch(watchCtx)
		if !stopInit() {
			err = errors.Join(err, ctx.Err())
		}
	}
	if err != nil || events == nil {
		cancel()
		l.mu.Lock()
		l.done = nil
		if err != nil {
			l.cancel = nil
		}
		l.mu.Unlock()
		close(done)
		if err != nil {
			return fmt.Errorf("sentinel: start rule source: %w", err)
		}
		return nil
	}
	go l.watch(watchCtx, events, done)
	return nil
}

func (l *Limiter) watch(ctx context.Context, events <-chan spi.ConfigEvent, done chan struct{}) {
	defer close(done)
	defer func() {
		if v := recover(); v != nil {
			slog.Error("sentinel: rule watch panic", "panic", v)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if !ok {
				return
			}
			if err := l.apply(e); err != nil && ctx.Err() == nil {
				l.cfg.onError(err)
			}
		}
	}
}

func (l *Limiter) Health(ctx context.Context) error {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.stopped || l.active == nil {
		return errors.New("sentinel: not ready")
	}
	select {
	case <-l.done:
		return errors.New("sentinel: watch closed")
	default:
		return ctx.Err()
	}
}

func (l *Limiter) OnStop(ctx context.Context) error {
	l.mu.Lock()
	l.stopped = true
	if l.cancel != nil {
		l.cancel()
	}
	done := l.done
	var err error
	for k := range l.active {
		err = errors.Join(err, flow.ClearRulesOfResource(l.prefix+k))
	}
	l.active = nil
	l.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
	return err
}
