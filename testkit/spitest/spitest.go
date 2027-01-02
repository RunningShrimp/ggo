// Package spitest checks shared SPI contracts against a fresh adapter supplied
// by each test. Factories own their fixtures and register cleanup with t.Cleanup.
package spitest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	timeout         = 3 * time.Second
	maxRefillWindow = 100 * time.Millisecond
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// async runs blocking SPI methods with an explicit join and surfaces worker
// panics in the calling test. The caller owns cancellation of fn.
func async(fn func() error) <-chan error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- fmt.Errorf("SPI panic: %v", v)
			}
		}()
		done <- fn()
	}()
	return done
}

func wait(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("SPI call did not return: %w", ctx.Err())
	}
}

func validateConfigSnapshot(snap spi.ConfigEvent) error {
	trimmed := bytes.TrimSpace(snap.Data)
	if len(trimmed) == 0 {
		return errors.New("empty configuration snapshot")
	}
	switch snap.Format {
	case spi.FormatJSON:
		if !json.Valid(trimmed) {
			return errors.New("invalid JSON configuration snapshot")
		}
		return nil
	case spi.FormatYAML:
		return nil
	default:
		return fmt.Errorf("unsupported configuration format %v", snap.Format)
	}
}

// TestConfigSource checks snapshot validity, canceled context handling, and
// cancellation of dynamic watches. Static sources may return (nil, nil) from Watch.
func TestConfigSource(t *testing.T, factory func(t *testing.T) spi.ConfigSource) {
	t.Helper()
	src := factory(t)
	if contract.IsNil(src) || strings.TrimSpace(src.Name()) == "" {
		t.Fatal("missing source name")
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	canceledCtx, ccancel := context.WithCancel(ctx)
	ccancel()
	if _, err := src.Load(canceledCtx); err == nil {
		t.Fatal("Load accepted canceled context")
	}
	if ch, err := src.Watch(canceledCtx); err == nil && ch != nil {
		t.Fatal("Watch returned open channel for canceled context")
	}

	snap, err := src.Load(ctx)
	check(t, err)
	check(t, validateConfigSnapshot(snap))

	watchCtx, stop := context.WithCancel(ctx)
	ch, err := src.Watch(watchCtx)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	if ch == nil {
		stop()
		return
	}
	stop()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return
			}
			check(t, validateConfigSnapshot(ev))
		case <-ctx.Done():
			t.Fatal("Watch channel stayed open after cancellation")
		}
	}
}

// TestConfigSourceWatch verifies dynamic Watch reload delivery when update can
// trigger a source change. Static sources returning (nil, nil) are skipped.
func TestConfigSourceWatch(
	t *testing.T,
	factory func(t *testing.T) (spi.ConfigSource, func(spi.ConfigEvent) error),
) {
	t.Helper()
	src, update := factory(t)
	if contract.IsNil(src) || update == nil {
		t.Fatal("missing source or update callback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	initial, err := src.Load(ctx)
	check(t, err)
	check(t, validateConfigSnapshot(initial))

	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	ch, err := src.Watch(watchCtx)
	check(t, err)
	if ch == nil {
		t.Skip("static ConfigSource returned (nil, nil) from Watch")
	}

	next := spi.ConfigEvent{
		Data:    []byte(`{"spitest":"reloaded"}`),
		Format:  spi.FormatJSON,
		Version: "v2",
	}
	if initial.Format == spi.FormatYAML {
		next = spi.ConfigEvent{Data: []byte("spitest: reloaded\n"), Format: spi.FormatYAML, Version: "v2"}
	}
	check(t, update(next))

	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("Watch channel closed before delivering update")
		}
		check(t, validateConfigSnapshot(ev))
		if !bytes.Equal(bytes.TrimSpace(ev.Data), bytes.TrimSpace(next.Data)) || ev.Format != next.Format {
			t.Fatalf("unexpected Watch event: got (%v, %q), want (%v, %q)", ev.Format, ev.Data, next.Format, next.Data)
		}
		if next.Version != "" && ev.Version != "" && ev.Version != next.Version {
			t.Fatalf("unexpected Watch version: got %q, want %q", ev.Version, next.Version)
		}
	case <-ctx.Done():
		t.Fatal("Watch did not emit reloaded snapshot before timeout")
	}

	stop()
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-ctx.Done():
			t.Fatal("Watch channel stayed open after cancellation")
		}
	}
}

// TestRegistryDiscovery verifies registration, service isolation, watch updates,
// Watch.Stop unblocking, canceled contexts, and concurrent Register/Instances calls.
func TestRegistryDiscovery(t *testing.T, factory func(t *testing.T) (spi.Registry, spi.Discovery)) {
	t.Helper()
	for i, name := range []string{"http", "multi"} {
		endpoints := []string{"http://127.0.0.1:8080", "grpc://127.0.0.1:9090"}[:i+1]
		t.Run(name, func(t *testing.T) {
			reg, discovery := factory(t)
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			inst := spi.ServiceInstance{
				ID: "spitest-1", Name: "spitest", Endpoints: slices.Clone(endpoints),
				Weight: 1, Ephemeral: true, Metadata: map[string]string{"zone": "east"},
			}
			cctx, ccancel := context.WithCancel(ctx)
			ccancel()
			if err := reg.Register(cctx, inst); err == nil {
				t.Fatal("Register accepted canceled context")
			}
			if _, err := discovery.Instances(cctx, inst.Name); err == nil {
				t.Fatal("Instances accepted canceled context")
			}
			if err := reg.Deregister(cctx, inst); err == nil {
				t.Fatal("Deregister accepted canceled context")
			}
			if cw, err := discovery.Watch(cctx, inst.Name); err == nil {
				if cw != nil {
					_ = cw.Stop()
				}
				t.Fatal("Watch accepted canceled context")
			}

			matches := func(rows []spi.ServiceInstance) bool {
				return len(rows) == 1 && rows[0].ID == inst.ID && rows[0].Name == inst.Name &&
					rows[0].Metadata["zone"] == "east" && slices.Equal(rows[0].Endpoints, endpoints)
			}
			watch, err := discovery.Watch(ctx, inst.Name)
			check(t, err)
			defer func() { check(t, watch.Stop()) }()
			check(t, reg.Register(ctx, inst))
			rows, err := discovery.Instances(ctx, inst.Name)
			check(t, err)
			if !matches(rows) {
				t.Fatalf("registered instance mismatch: %+v", rows)
			}
			otherRows, err := discovery.Instances(ctx, "spitest-other")
			check(t, err)
			if len(otherRows) != 0 {
				t.Fatalf("service isolation violated: spitest-other returned %+v", otherRows)
			}
			check(t, wait(t, ctx, async(func() error {
				for ctx.Err() == nil {
					snapshot, err := watch.Next()
					if err != nil || matches(snapshot) {
						return err
					}
				}
				return ctx.Err()
			})))
			check(t, reg.Deregister(ctx, inst))
			rows, err = discovery.Instances(ctx, inst.Name)
			check(t, err)
			if len(rows) != 0 {
				t.Fatalf("stale registration: %+v", rows)
			}
			check(t, wait(t, ctx, async(func() error {
				for ctx.Err() == nil {
					snapshot, err := watch.Next()
					if err != nil || len(snapshot) == 0 {
						return err
					}
				}
				return ctx.Err()
			})))
			check(t, watch.Stop())

			unblock, err := discovery.Watch(ctx, inst.Name)
			check(t, err)
			entered := make(chan struct{})
			nextDone := async(func() error {
				close(entered)
				_, err := unblock.Next()
				return err
			})
			<-entered
			check(t, unblock.Stop())
			if err := wait(t, ctx, nextDone); err == nil {
				// Some adapters deliver an initial empty snapshot before blocking; drain once more.
				drained := async(func() error {
					_, err := unblock.Next()
					return err
				})
				if wait(t, ctx, drained) == nil {
					t.Fatal("Watch.Next stayed open after Stop")
				}
			}
		})
	}

	t.Run("concurrent", func(t *testing.T) {
		reg, discovery := factory(t)
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		const workers = 8
		start := make(chan struct{})
		var (
			wg         sync.WaitGroup
			mu         sync.Mutex
			errs       []error
			registered []spi.ServiceInstance
		)
		record := func(err error) {
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}
		for i := range workers {
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						record(fmt.Errorf("registry worker panic: %v", r))
					}
				}()
				<-start
				if i%2 == 0 {
					inst := spi.ServiceInstance{
						ID: fmt.Sprintf("spitest-conc-%d", i), Name: "spitest",
						Endpoints: []string{"http://127.0.0.1:8080"},
						Weight:    1, Ephemeral: true, Metadata: map[string]string{"zone": "west"},
					}
					if err := reg.Register(ctx, inst); err != nil {
						record(err)
						return
					}
					mu.Lock()
					registered = append(registered, inst)
					mu.Unlock()
				} else {
					_, err := discovery.Instances(ctx, "spitest")
					record(err)
				}
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			t.Error(err)
		}
		for _, inst := range registered {
			check(t, reg.Deregister(ctx, inst))
		}
	})
}

// TxProbe writes using the transaction in ctx and reads committed state
// independently of the transaction.
type TxProbe interface {
	Insert(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
}

// TestTxManager verifies commit, rollback, panic propagation, savepoint isolation
// (error and panic), canceled ctx rollback, WithReadOnly, WithIsolation, invalid
// TxOption rejection, and concurrent transactions.
func TestTxManager(t *testing.T, factory func(t *testing.T) (spi.TxManager, TxProbe)) {
	t.Helper()
	tx, probe := factory(t)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	assertVisible := func(key string, want bool) {
		t.Helper()
		found, err := probe.Exists(ctx, key)
		check(t, err)
		if found != want {
			t.Fatalf("visibility of %q = %v, want %v", key, found, want)
		}
	}
	abort := errors.New("spitest: abort")

	if err := tx.WithinTx(ctx, nil); err == nil {
		t.Fatal("nil transaction callback accepted")
	}
	for _, opt := range []spi.TxOption{nil, spi.WithIsolation(spi.IsolationLevel(-1))} {
		if err := tx.WithinTx(ctx, func(context.Context) error { return nil }, opt); err == nil {
			t.Fatal("invalid TxOption accepted")
		}
	}

	cctx, ccancel := context.WithCancel(ctx)
	ccancel()
	if err := tx.WithinTx(cctx, func(tc context.Context) error {
		return probe.Insert(tc, "canceled-pre")
	}); err == nil {
		t.Fatal("WithinTx accepted pre-canceled context")
	}

	check(t, tx.WithinTx(ctx, func(tc context.Context) error {
		return probe.Insert(tc, "committed")
	}))
	assertVisible("committed", true)

	if err := tx.WithinTx(ctx, func(tc context.Context) error {
		return cmp.Or(probe.Insert(tc, "aborted"), abort)
	}); !errors.Is(err, abort) {
		t.Fatalf("transaction lost callback error: %v", err)
	}
	assertVisible("aborted", false)

	func() {
		defer func() {
			got := recover()
			if e, ok := got.(error); !ok || !errors.Is(e, abort) {
				t.Fatalf("lost callback panic: %v", got)
			}
		}()
		_ = tx.WithinTx(ctx, func(tc context.Context) error {
			if err := probe.Insert(tc, "panic"); err != nil {
				return err
			}
			panic(abort)
		})
	}()
	assertVisible("panic", false)

	check(t, tx.WithinTx(ctx, func(tc context.Context) error {
		if err := probe.Insert(tc, "outer"); err != nil {
			return err
		}
		err := tx.WithinTx(tc, func(sc context.Context) error {
			return cmp.Or(probe.Insert(sc, "nested"), abort)
		}, spi.WithSavepoint(true))
		if !errors.Is(err, abort) {
			return fmt.Errorf("savepoint lost callback error: %w", err)
		}
		return probe.Insert(tc, "after")
	}))
	assertVisible("outer", true)
	assertVisible("nested", false)
	assertVisible("after", true)

	check(t, tx.WithinTx(ctx, func(tc context.Context) error {
		if err := probe.Insert(tc, "sp-panic-outer"); err != nil {
			return err
		}
		func() {
			defer func() {
				got := recover()
				if e, ok := got.(error); !ok || !errors.Is(e, abort) {
					t.Fatalf("lost savepoint panic: %v", got)
				}
			}()
			_ = tx.WithinTx(tc, func(sc context.Context) error {
				if err := probe.Insert(sc, "sp-panic-inner"); err != nil {
					return err
				}
				panic(abort)
			}, spi.WithSavepoint(true))
		}()
		return probe.Insert(tc, "sp-panic-after")
	}))
	assertVisible("sp-panic-outer", true)
	assertVisible("sp-panic-inner", false)
	assertVisible("sp-panic-after", true)

	midCtx, midCancel := context.WithCancel(ctx)
	if err := tx.WithinTx(midCtx, func(tc context.Context) error {
		if err := probe.Insert(tc, "canceled-mid-tx"); err != nil {
			return err
		}
		midCancel()
		return nil
	}); err == nil {
		t.Fatal("WithinTx committed after context cancellation")
	}
	assertVisible("canceled-mid-tx", false)

	check(t, tx.WithinTx(ctx, func(tc context.Context) error {
		return tx.WithinTx(tc, func(context.Context) error { return nil }, spi.WithReadOnly(true))
	}, spi.WithReadOnly(true)))

	check(t, tx.WithinTx(ctx, func(tc context.Context) error {
		return probe.Insert(tc, "iso-rc")
	}, spi.WithIsolation(spi.IsolationReadCommitted)))
	assertVisible("iso-rc", true)
	check(t, tx.WithinTx(ctx, func(tc context.Context) error {
		return probe.Insert(tc, "iso-ser")
	}, spi.WithIsolation(spi.IsolationSerializable)))
	assertVisible("iso-ser", true)

	t.Run("concurrent", func(t *testing.T) {
		ctxTx, ctxProbe := factory(t)
		const workers = 8
		start := make(chan struct{})
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			errs []error
		)
		for i := range workers {
			key := fmt.Sprintf("conc-%d", i)
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						mu.Lock()
						errs = append(errs, fmt.Errorf("tx worker panic: %v", r))
						mu.Unlock()
					}
				}()
				<-start
				if err := ctxTx.WithinTx(ctx, func(tc context.Context) error {
					return ctxProbe.Insert(tc, key)
				}); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			t.Error(err)
		}
		for i := range workers {
			key := fmt.Sprintf("conc-%d", i)
			found, err := ctxProbe.Exists(ctx, key)
			check(t, err)
			if !found {
				t.Fatalf("concurrent transaction key %q missing", key)
			}
		}
	})
}

func waitForRefill(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay + 10*time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestLimiter expects a fresh two-request burst per key. It checks sequential
// and concurrent bursts, canceled ctx handling, and bounded refill recovery
// whenever retryAfter <= 100ms (adapters with longer windows can test refill
// separately via TestLimiterRefill).
func TestLimiter(t *testing.T, factory func(t *testing.T) spi.Limiter) {
	t.Helper()
	limiter := factory(t)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	allow := func(callCtx context.Context, key string) (bool, time.Duration, error) {
		ok, retry, err := limiter.Allow(callCtx, key)
		if err == nil && !ok && retry <= 0 {
			return false, retry, errors.New("denied request missing positive retry delay")
		}
		return ok, retry, err
	}

	cctx, ccancel := context.WithCancel(ctx)
	ccancel()
	if ok, _, err := limiter.Allow(cctx, "canceled"); ok || err == nil {
		t.Fatalf("canceled Allow = (%t, %v), want (false, error)", ok, err)
	}

	var firstRetry time.Duration
	for _, key := range []string{"a", "b"} {
		for i := range 3 {
			ok, retry, err := allow(ctx, key)
			check(t, err)
			if ok != (i < 2) {
				t.Fatalf("key %s call %d allowed=%t", key, i+1, ok)
			}
			if key == "a" && i == 2 {
				firstRetry = retry
			}
		}
	}
	if firstRetry > 0 && firstRetry <= maxRefillWindow {
		check(t, waitForRefill(ctx, firstRetry))
		ok, _, err := allow(ctx, "a")
		check(t, err)
		if !ok {
			t.Fatalf("key a did not refill after %s", firstRetry)
		}
	}

	var allowed atomic.Int32
	start := make(chan struct{})
	done := make([]<-chan error, 8)
	for i := range done {
		done[i] = async(func() error {
			<-start
			ok, _, err := allow(ctx, "contended")
			if ok {
				allowed.Add(1)
			}
			return err
		})
	}
	close(start)
	for _, d := range done {
		if err := wait(t, ctx, d); err != nil {
			t.Error(err)
		}
	}
	if got := allowed.Load(); got != 2 {
		t.Fatalf("concurrent burst allowed %d, want 2", got)
	}
}

// TestLimiterRefill verifies token refill recovery for a limiter configured
// with a short retry window (retryAfter <= 100ms).
func TestLimiterRefill(t *testing.T, factory func(t *testing.T) spi.Limiter) {
	t.Helper()
	limiter := factory(t)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	var retry time.Duration
	for range 16 {
		ok, d, err := limiter.Allow(ctx, "refill")
		check(t, err)
		if !ok {
			retry = d
			break
		}
	}
	if retry <= 0 || retry > maxRefillWindow {
		t.Fatalf("expected retryAfter in (0, %s], got %s", maxRefillWindow, retry)
	}
	check(t, waitForRefill(ctx, retry))
	ok, _, err := limiter.Allow(ctx, "refill")
	check(t, err)
	if !ok {
		t.Fatalf("limiter did not refill after %s", retry)
	}
}

// TestComponentLifecycle checks idempotent hooks, stop-without-start rollback,
// canceled context handling, and drains workers before cancelling their Serve
// context, matching Host phase 5.
func TestComponentLifecycle(t *testing.T, factory func(t *testing.T) host.Component) {
	t.Helper()

	t.Run("stop_without_start", func(t *testing.T) {
		c := factory(t)
		if contract.IsNil(c) || strings.TrimSpace(c.Name()) == "" {
			t.Fatal("missing component name")
		}
		if s, ok := c.(host.Stopper); ok {
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			for range 2 {
				check(t, s.OnStop(ctx))
			}
		}
	})

	t.Run("canceled_ctx", func(t *testing.T) {
		c := factory(t)
		if contract.IsNil(c) || strings.TrimSpace(c.Name()) == "" {
			t.Fatal("missing component name")
		}
		cctx, ccancel := context.WithCancel(t.Context())
		ccancel()
		if s, ok := c.(host.Starter); ok {
			if err := s.OnStart(cctx); err == nil {
				t.Fatal("OnStart accepted canceled context")
			}
		}
	})

	c := factory(t)
	if contract.IsNil(c) || strings.TrimSpace(c.Name()) == "" {
		t.Fatal("missing component name")
	}
	compCtx, stop := context.WithCancel(t.Context())
	defer stop()
	if s, ok := c.(host.Starter); ok {
		check(t, s.OnStart(compCtx))
		check(t, s.OnStart(compCtx))
	}
	if s, ok := c.(host.Stopper); ok {
		defer func() {
			stop()
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			for range 2 {
				if err := s.OnStop(ctx); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	tr, transport := c.(host.Transport)
	if transport {
		if tr.Role() == host.RoleUnknown {
			t.Fatal("unspecified transport role")
		}
		_, err := tr.Bind(compCtx)
		check(t, err)
	}
	if h, ok := c.(host.HealthChecker); ok {
		check(t, h.Health(compCtx))
		check(t, h.Health(compCtx))
	}
	if !transport {
		return
	}
	// Coordinate Serve launch and Drain transition via channels and atomic state.
	started := make(chan struct{})
	var draining atomic.Bool
	serveDone := async(func() error {
		close(started)
		err := tr.Serve(compCtx)
		if !draining.Load() {
			return fmt.Errorf("%s Serve returned before Drain: %w", tr.Name(), err)
		}
		return err
	})
	<-started
	if h, ok := c.(host.HealthChecker); ok {
		check(t, h.Health(compCtx))
	}
	select {
	case err := <-serveDone:
		t.Fatal(err)
	default:
	}
	drainCtx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	drain := func() error { return tr.Drain(drainCtx) }
	draining.Store(true)
	err := wait(t, drainCtx, async(drain))
	if err != nil || drainCtx.Err() != nil {
		stop()
		t.Fatalf("%s failed to drain while Serve context was live: %v (%v)", tr.Name(), err, drainCtx.Err())
	}
	if tr.Role() != host.RoleWorker {
		stop()
	}
	check(t, wait(t, drainCtx, serveDone))
	check(t, wait(t, drainCtx, async(drain)))
}
