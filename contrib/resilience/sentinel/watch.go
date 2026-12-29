package sentinelresilience

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/alibaba/sentinel-golang/core/flow"
)

const (
	minWatchBackoff = 50 * time.Millisecond
	maxWatchBackoff = 5 * time.Second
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

// OnStart installs static rules or loads and watches the configured ConfigSource.
// If startup fails, any rules installed during OnStart are rolled back.
func (l *Limiter) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("sentinel: nil context")
	}
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return errors.New("sentinel: stopped")
	}
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return err
	}
	if l.cfg.source == nil {
		if l.pending != nil {
			if err := l.installPreparedLocked(l.pending); err != nil {
				l.mu.Unlock()
				return err
			}
			l.pending = nil
		}
		l.mu.Unlock()
		return nil
	}
	if l.cancel != nil {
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
		var rollbackErr error
		if err != nil {
			l.cancel = nil
			rollbackErr = l.clearActiveLocked()
		}
		l.mu.Unlock()
		close(done)
		if err != nil {
			return fmt.Errorf("sentinel: start rule source: %w", errors.Join(err, rollbackErr))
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
			slog.Error("sentinel: rule watch panic", "panic", v, "stack", string(debug.Stack()))
		}
	}()
	backoff := minWatchBackoff
	for {
		if events == nil {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			next, err := l.cfg.source.Watch(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				l.cfg.onError(fmt.Errorf("sentinel: rewatch rules: %w", err))
				backoff = min(backoff*2, maxWatchBackoff)
				continue
			}
			if next == nil {
				l.cfg.onError(errors.New("sentinel: rewatch returned nil channel"))
				backoff = min(backoff*2, maxWatchBackoff)
				continue
			}
			events = next
		}
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			backoff = minWatchBackoff
			if err := l.apply(e); err != nil && ctx.Err() == nil {
				l.cfg.onError(err)
			}
		}
	}
}

// Health verifies rules are active and any dynamic watch loop is still running.
func (l *Limiter) Health(ctx context.Context) error {
	if ctx == nil {
		return errors.New("sentinel: nil context")
	}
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

// OnStop cancels dynamic watching, clears installed Sentinel rules, and waits for shutdown.
func (l *Limiter) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("sentinel: nil context")
	}
	l.mu.Lock()
	l.stopped = true
	l.pending = nil
	if l.cancel != nil {
		l.cancel()
	}
	done := l.done
	err := l.clearActiveLocked()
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
