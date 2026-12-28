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
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

const timeout = 3 * time.Second

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Run blocking SPI methods with an explicit join and surface worker panics
// in the calling test. The caller owns cancellation of fn.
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

// TestConfigSource checks snapshot validity and cancellation of dynamic watches.
// Static sources may return (nil, nil) from Watch.
func TestConfigSource(t *testing.T, factory func(t *testing.T) spi.ConfigSource) {
	t.Helper()
	src := factory(t)
	if contract.IsNil(src) || strings.TrimSpace(src.Name()) == "" {
		t.Fatal("missing source name")
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	snap, err := src.Load(ctx)
	check(t, err)
	trimmed := bytes.TrimSpace(snap.Data)
	if len(trimmed) == 0 || (snap.Format != spi.FormatJSON && snap.Format != spi.FormatYAML) || (snap.Format == spi.FormatJSON && !json.Valid(trimmed)) || (snap.Format == spi.FormatYAML && !validYAML(trimmed)) {
		t.Fatal("empty or invalid configuration snapshot")
	}
	watchCtx, stop := context.WithCancel(ctx)
	ch, err := src.Watch(watchCtx)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	stop()
	for ch != nil {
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

func validYAML(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	hasContent, inBlock := false, false
	for line := range strings.SplitSeq(string(data), "\n") {
		for _, r := range line {
			if r < 0x20 && r != '\t' && r != '\r' || r == 0x7f {
				return false
			}
		}
		if strings.HasPrefix(line, "\t") && !inBlock {
			return false
		}
		t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if t == "" || strings.HasPrefix(t, "#") || t == "---" || t == "..." {
			continue
		}
		hasContent = true
		if strings.HasSuffix(t, "|") || strings.HasSuffix(t, ">") || strings.HasSuffix(t, "|-") || strings.HasSuffix(t, ">-") {
			inBlock = true
		} else if !strings.HasPrefix(line, " ") {
			inBlock = false
		}
	}
	return hasContent
}

// TestRegistryDiscovery verifies that one registration survives both discovery
// paths with all its endpoints and metadata, then disappears after deregistration.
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
			matches := func(rows []spi.ServiceInstance) bool {
				return len(rows) == 1 && rows[0].ID == inst.ID && rows[0].Name == inst.Name && rows[0].Metadata["zone"] == "east" && slices.Equal(rows[0].Endpoints, endpoints)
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
		})
	}
}

// TxProbe writes using the transaction in ctx and reads committed state
// independently of the transaction.
type TxProbe interface {
	Insert(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
}

// TestTxManager verifies commit, rollback, panic propagation and savepoint isolation.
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
	write := func(key string, result error) func(context.Context) error {
		return func(tc context.Context) error {
			return cmp.Or(probe.Insert(tc, key), result)
		}
	}
	check(t, tx.WithinTx(ctx, write("committed", nil)))
	assertVisible("committed", true)
	if err := tx.WithinTx(ctx, write("aborted", abort)); !errors.Is(err, abort) {
		t.Fatalf("transaction lost callback error: %v", err)
	}
	assertVisible("aborted", false)
	func() {
		defer func() {
			if got := recover(); got != abort {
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
		err := tx.WithinTx(tc, write("nested", abort), spi.WithSavepoint(true))
		if !errors.Is(err, abort) {
			return fmt.Errorf("savepoint lost callback error: %v", err)
		}
		return probe.Insert(tc, "after")
	}))
	assertVisible("outer", true)
	assertVisible("nested", false)
	assertVisible("after", true)
}

// TestLimiter expects a fresh two-request burst per key with no refill during
// the test. Exercise both sequential and contended decisions on distinct keys.
func TestLimiter(t *testing.T, factory func(t *testing.T) spi.Limiter) {
	t.Helper()
	limiter := factory(t)
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	allow := func(key string) (bool, error) {
		ok, retry, err := limiter.Allow(ctx, key)
		if err == nil && !ok && retry <= 0 {
			return false, errors.New("denied request missing positive retry delay")
		}
		return ok, err
	}
	for _, key := range []string{"a", "b"} {
		for i := range 3 {
			ok, err := allow(key)
			check(t, err)
			if ok != (i < 2) {
				t.Fatalf("key %s call %d allowed=%t", key, i+1, ok)
			}
		}
	}
	var allowed atomic.Int32
	start := make(chan struct{})
	done := make([]<-chan error, 8)
	for i := range done {
		done[i] = async(func() error {
			<-start
			ok, err := allow("contended")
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

// TestComponentLifecycle checks idempotent hooks and drains workers before
// cancelling their Serve context, matching Host phase 5.
func TestComponentLifecycle(t *testing.T, factory func(t *testing.T) host.Component) {
	t.Helper()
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
	started := make(chan struct{})
	serveDone := async(func() error { close(started); return tr.Serve(compCtx) })
	<-started
	runtime.Gosched()
	select {
	case err := <-serveDone:
		t.Fatalf("%s Serve returned before Drain: %v", tr.Name(), err)
	case <-time.After(10 * time.Millisecond):
	}
	drainCtx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	drain := func() error { return tr.Drain(drainCtx) }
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
