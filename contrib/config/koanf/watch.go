package koanfconfig

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
)

type watcher interface{ Watch(func(any, error)) error }

// The external callback retains only this mailbox. It never writes to out.
// Clearing both channels makes late callbacks inert and releases their queues.
type mailbox struct {
	mu      sync.Mutex
	changed chan struct{}
	failed  chan error
}

func (m *mailbox) notify(_ any, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		select {
		case m.failed <- err:
		default:
		}
		return
	}
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

func (s *Source) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.cfg.watch {
		return nil, nil
	}
	s.mu.Lock()
	last := s.last
	s.mu.Unlock()
	if last == "" {
		ev, err := s.Load(ctx)
		if err != nil {
			return nil, err
		}
		last = ev.Version
	}
	s.mu.Lock()
	if s.stopped || s.cancel != nil {
		s.mu.Unlock()
		return nil, errors.New("koanf: stopped or already watching")
	}
	providers := s.providers()
	watchCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()

	changed, failed := make(chan struct{}, 1), make(chan error, 1)
	box := &mailbox{changed: changed, failed: failed}
	out := make(chan spi.ConfigEvent, 1)
	abortSetup := func(started []any, timedOut bool) {
		box.mu.Lock()
		box.changed, box.failed = nil, nil
		close(out)
		box.mu.Unlock()
		cancel()
		s.mu.Lock()
		if !s.stopped {
			s.cancel = nil
		}
		if timedOut {
			s.pendingWatch = true
		}
		s.mu.Unlock()
		if timedOut {
			return
		}
		for _, p := range started {
			if u, ok := p.(interface{ Unwatch() error }); ok {
				if err := cleanup("Unwatch", u.Unwatch); err != nil {
					s.report(err)
				}
			}
		}
	}
	count := 0
	var started []any
	for _, p := range providers {
		if w, ok := p.(watcher); ok {
			count++
			ready := make(chan error, 1)
			s.wg.Go(func() {
				defer func() {
					if p := recover(); p != nil {
						ready <- fmt.Errorf("koanf: watch panic: %v", p)
					}
				}()
				if err := watchCtx.Err(); err != nil {
					ready <- err
					return
				}
				ready <- w.Watch(box.notify)
			})
			setup, stop := context.WithTimeout(watchCtx, time.Second)
			var err error
			select {
			case err = <-ready:
				if err == nil {
					err = setup.Err()
				}
			case <-setup.Done():
				err = setup.Err()
			}
			stop()
			if err != nil {
				timedOut := errors.Is(err, context.DeadlineExceeded)
				if timedOut {
					s.report(err)
				}
				abortSetup(started, timedOut)
				return nil, fmt.Errorf("koanf: watch provider: %w", err)
			}
			started = append(started, p)
		}
	}
	if count == 0 {
		abortSetup(nil, false)
		return nil, errors.New("koanf: no watchable provider")
	}
	context.AfterFunc(watchCtx, func() {
		box.mu.Lock()
		box.changed, box.failed = nil, nil
		close(out)
		box.mu.Unlock()
		if err := s.OnStop(context.WithoutCancel(ctx)); err != nil {
			s.report(err)
		}
	})
	box.notify(nil, nil) // Close the load/subscribe race.
	s.wg.Go(func() {
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				s.report(fmt.Errorf("koanf: reload panic: %v", p))
			}
		}()
		for {
			select {
			case <-watchCtx.Done():
				return
			case err := <-failed:
				s.report(err)
			case <-changed:
				ev, err := s.Load(watchCtx)
				if watchCtx.Err() != nil {
					return
				}
				if err != nil {
					s.report(err)
					continue
				}
				if ev.Version == last {
					continue
				}
				last = ev.Version
				box.mu.Lock()
				if box.changed != nil && watchCtx.Err() == nil {
					select {
					case <-out:
					default:
					}
					out <- ev
				}
				box.mu.Unlock()
			}
		}
	})
	return out, nil
}

func (s *Source) report(err error) {
	defer func() {
		if recover() != nil {
			slog.Error("koanf: error callback panicked")
		}
	}()
	s.cfg.onError(err)
}
