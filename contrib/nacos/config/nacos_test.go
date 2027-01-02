package nacosconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/contrib/nacos/internal/nacosx"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

type fakeConfigClient struct {
	mu       sync.Mutex
	calls    []string
	content  string
	getErr   error
	lstErr   error
	onChange func(namespace, group, dataId, data string)
	closed   bool
	canceled int
	getHook  func()
}

func (f *fakeConfigClient) GetConfig(param vo.ConfigParam) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "get")
	hook := f.getHook
	err := f.getErr
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	content := f.content
	f.mu.Unlock()
	return content, err
}

func (f *fakeConfigClient) ListenConfig(param vo.ConfigParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "listen")
	if f.lstErr != nil {
		return f.lstErr
	}
	f.onChange = param.OnChange
	return nil
}

func (f *fakeConfigClient) CancelListenConfig(param vo.ConfigParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "cancel")
	f.canceled++
	f.onChange = nil
	return nil
}

func (f *fakeConfigClient) CloseClient() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "close")
	f.closed = true
}

func (f *fakeConfigClient) push(data string) {
	f.mu.Lock()
	fn := f.onChange
	f.mu.Unlock()
	if fn != nil {
		fn("public", "DEFAULT_GROUP", "app.json", data)
	}
}

func (f *fakeConfigClient) setContent(data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.content = data
}

func (f *fakeConfigClient) callOrder() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]string, len(f.calls))
	copy(cp, f.calls)
	return cp
}

type sampleCfg struct {
	Version  int64 `json:"version"`
	MaxItems int   `json:"maxItems"`
}

func parseVersion(data []byte) (int64, error) {
	var c sampleCfg
	if err := json.Unmarshal(data, &c); err != nil {
		return 0, err
	}
	return c.Version, nil
}

func validateCfg(data []byte) error {
	var c sampleCfg
	if err := json.Unmarshal(data, &c); err != nil {
		return err
	}
	if c.MaxItems <= 0 {
		return errors.New("maxItems must be positive")
	}
	return nil
}

func TestInterfaceCompliance(t *testing.T) {
	var _ spi.ConfigSource = (*Source)(nil)
	var _ host.Component = (*Source)(nil)
	var _ host.Starter = (*Source)(nil)
	var _ host.Stopper = (*Source)(nil)
}

func TestNewRejectsNilOptionAndMissingDataID(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := New(WithGroup("DEFAULT_GROUP")); err == nil {
		t.Fatal("expected error for missing data ID")
	}
}

func TestWatchSubscribeThenReReadAndHotReload(t *testing.T) {
	fc := &fakeConfigClient{content: `{"version":1,"maxItems":100}`}
	var mu sync.Mutex
	var errs []error

	src, err := New(
		WithDataID("app.json"),
		WithGroup("DEFAULT_GROUP"),
		WithNamespace("public"),
		WithFormat(spi.FormatJSON),
		WithVersionParser(parseVersion),
		WithValidator(validateCfg),
		WithOnError(func(err error) {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}),
		withClient(fc),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Verify ListenConfig runs BEFORE the re-read GetConfig.
	ch, err := src.Watch(ctx)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}

	calls := fc.callOrder()
	if len(calls) < 2 || calls[0] != "listen" || calls[1] != "get" {
		t.Fatalf("expected subscribe-then-re-read order [listen get], got %v", calls)
	}

	ev1 := <-ch
	if string(ev1.Data) != `{"version":1,"maxItems":100}` {
		t.Fatalf("unexpected initial event: %s", ev1.Data)
	}

	// Valid update 100 -> 200 (version 2).
	fc.push(`{"version":2,"maxItems":200}`)
	ev2 := <-ch
	if string(ev2.Data) != `{"version":2,"maxItems":200}` {
		t.Fatalf("unexpected v2 event: %s", ev2.Data)
	}

	// Invalid update (-1, version 3) must be rejected while retaining v2 (200).
	fc.push(`{"version":3,"maxItems":-1}`)
	// Out-of-order stale version (version 1) must be rejected.
	fc.push(`{"version":1,"maxItems":50}`)
	// Empty payload after versioned snapshot must be rejected.
	fc.push("")

	select {
	case unexpected := <-ch:
		t.Fatalf("expected invalid/stale/empty updates to be rejected, got %s", unexpected.Data)
	case <-time.After(40 * time.Millisecond):
	}

	snap, err := src.Load(ctx)
	if err != nil {
		// Load calls GetConfig; ensure our cached snapshot via lastAccepted stays 200.
		t.Fatalf("Load: %v", err)
	}
	// If server still serves v1, Load must retain v2 snapshot!
	if string(snap.Data) != `{"version":2,"maxItems":200}` {
		t.Fatalf("expected retained v2 snapshot, got %s", snap.Data)
	}

	// Rollback with higher monotonic version (version 4 -> 100) is accepted.
	fc.push(`{"version":4,"maxItems":100}`)
	ev4 := <-ch
	if string(ev4.Data) != `{"version":4,"maxItems":100}` {
		t.Fatalf("unexpected rollback event: %s", ev4.Data)
	}

	mu.Lock()
	gotErrs := len(errs)
	mu.Unlock()
	if gotErrs < 3 {
		t.Fatalf("expected >= 3 rejection errors (invalid, stale, empty), got %d", gotErrs)
	}

	if err := src.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	// Idempotent second OnStop.
	if err := src.OnStop(context.Background()); err != nil {
		t.Fatalf("second OnStop: %v", err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if fc.closed || fc.canceled != 1 {
		t.Fatalf("expected borrowed client closed=false and canceled=1, got closed=%v canceled=%d", fc.closed, fc.canceled)
	}
}

func TestWatchRaceGapClosedByReRead(t *testing.T) {
	fc := &fakeConfigClient{content: `{"version":1,"maxItems":100}`}
	src, err := New(
		WithDataID("app.json"),
		WithVersionParser(parseVersion),
		WithValidator(validateCfg),
		withClient(fc),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Simulate update happening between ListenConfig and re-read GetConfig.
	fc.getHook = func() {
		fc.setContent(`{"version":2,"maxItems":200}`)
	}
	ch, err := src.Watch(context.Background())
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer func() { _ = src.OnStop(context.Background()) }()

	ev := <-ch
	if string(ev.Data) != `{"version":2,"maxItems":200}` {
		t.Fatalf("expected re-read to pick up v2, got %s", ev.Data)
	}
}

func TestInitTimeoutClosesLateClient(t *testing.T) {
	release := make(chan struct{})
	late := &fakeConfigClient{}
	src, err := New(
		WithDataID("app.json"),
		WithInitTimeout(25*time.Millisecond),
		withClientFactory(func() (configClient, error) {
			<-release
			return late, nil
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := src.OnStart(context.Background()); err == nil {
		t.Fatal("expected timeout error")
	}
	close(release)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		late.mu.Lock()
		closed := late.closed
		late.mu.Unlock()
		if closed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected late client created after init timeout to be closed")
}

func TestSequenceVersionNumericBeyondNine(t *testing.T) {
	fc := &fakeConfigClient{content: `{"n":1}`}
	src, err := New(WithDataID("seq.json"), withClient(fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch, err := src.Watch(context.Background())
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer func() { _ = src.OnStop(context.Background()) }()
	<-ch
	for i := 2; i <= 10; i++ {
		fc.push(`{"n":` + string(rune('0'+(i%10))) + `,"i":` + time.Duration(i).String() + `}`)
		ev := <-ch
		if i == 9 && ev.Version != "9" {
			t.Fatalf("expected version \"9\", got %q", ev.Version)
		}
		if i == 10 && ev.Version != "10" {
			t.Fatalf("expected numeric version \"10\", got %q", ev.Version)
		}
	}
}

func TestSourceWithName(t *testing.T) {
	s, err := New(WithName("custom-nacos-cfg"), WithDataID("app.yaml"), withClient(&fakeConfigClient{}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if s.Name() != "custom-nacos-cfg" {
		t.Fatalf("Name() = %q, want custom-nacos-cfg", s.Name())
	}
}

func TestFactoryPanicIsObservable(t *testing.T) {
	s, err := New(WithDataID("service"), withClientFactory(func() (configClient, error) { panic("factory") }))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := s.OnStart(ctx); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("factory panic was not reported: %v", err)
	}
	if err := s.OnStop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStopJoinsAbandonedFactory(t *testing.T) {
	release := make(chan struct{})
	late := &fakeConfigClient{}
	s, err := New(WithDataID("service"), WithInitTimeout(25*time.Millisecond), withClientFactory(func() (configClient, error) { <-release; return late, nil }))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OnStart(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("init timeout: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := s.OnStop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("OnStop should wait for the abandoned factory: %v", err)
	}
	close(release)
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	late.mu.Lock()
	defer late.mu.Unlock()
	if !late.closed {
		t.Fatal("OnStop returned before late client was closed")
	}
}

type cancelPanicClient struct{ fakeConfigClient }

func (c *cancelPanicClient) CancelListenConfig(vo.ConfigParam) error { panic("cancel") }

func TestWatchCallbackPanicKeepsSnapshotAndCloses(t *testing.T) {
	fc := &cancelPanicClient{fakeConfigClient{content: "first"}}
	reported := make(chan error, 2)
	s, err := New(WithClient(fc), WithDataID("service"), WithOnError(func(err error) { reported <- err; panic("report") }), WithValidator(func(data []byte) error {
		if string(data) == "bad" {
			panic("validator")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out, err := s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-out
	fc.push("bad")
	select {
	case err := <-reported:
		if !strings.Contains(err.Error(), "panic") {
			t.Fatalf("rejection: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing callback panic")
	}
	fc.push("next")
	if ev := <-out; string(ev.Data) != "next" || ev.Version != "2" {
		t.Fatalf("event after rejection: %+v", ev)
	}
	cancel()
	select {
	case _, ok := <-out:
		if ok {
			t.Fatal("watch not closed")
		}
	case <-time.After(time.Second):
		t.Fatal("watch close timed out")
	}
	if err := s.OnStop(t.Context()); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("cancel panic was not reported: %v", err)
	}
	if fc.closed {
		t.Fatal("OnStop closed a caller-borrowed client")
	}
}

func TestConfigOnStopWaitsForActiveLoadAndChecksContext(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	fc := &fakeConfigClient{
		content: `{"version":1,"maxItems":10}`,
		getHook: func() {
			close(entered)
			<-release
		},
	}
	s, err := New(WithDataID("app.json"), withClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("load panic: %v", r)
			}
		}()
		_, err := s.Load(t.Context())
		done <- err
	})
	<-entered
	stopCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := s.OnStop(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected OnStop timeout while Load active, got %v", err)
	}
	fc.mu.Lock()
	closed := fc.closed
	fc.mu.Unlock()
	if closed {
		t.Fatal("CloseClient called while active Load still running")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	if fc.closed {
		t.Fatal("OnStop closed a caller-borrowed client")
	}
	fc.mu.Unlock()

	canceled, cancelCtx := context.WithCancel(t.Context())
	cancelCtx()
	if _, err := s.Watch(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled Watch error, got %v", err)
	}
	if nacosx.TimeoutMs(500*time.Microsecond) != 1 {
		t.Fatalf("expected sub-millisecond timeout clamped to 1ms, got %d", nacosx.TimeoutMs(500*time.Microsecond))
	}
}

func TestNewValidationTypedNilFormatAndMaxBytes(t *testing.T) {
	var typedNil *fakeConfigClient
	if _, err := New(WithDataID("app.json"), WithClient(typedNil)); err == nil {
		t.Fatal("expected typed-nil client rejected")
	}
	if _, err := New(WithDataID("app.json")); err == nil {
		t.Fatal("expected missing serverConfigs/client rejected")
	}
	if _, err := New(WithDataID("app.json"), WithFormat(spi.FormatUnknown), WithClient(&fakeConfigClient{})); err == nil {
		t.Fatal("expected invalid format rejected")
	}
	if _, err := New(WithDataID("app.json"), WithFormat(99), WithClient(&fakeConfigClient{})); err == nil {
		t.Fatal("expected unknown format enum rejected")
	}
	if _, err := New(WithDataID("app.json"), WithMaxBytes(0), WithClient(&fakeConfigClient{})); err == nil {
		t.Fatal("expected non-positive maxBytes rejected")
	}
	s, err := New(WithDataID("app.json"), WithMaxBytes(10), WithClient(&fakeConfigClient{content: `{"a":"1234567890"}`}))
	if err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	if err := s.OnStart(nilCtx); err == nil {
		t.Fatal("expected nil OnStart ctx rejected")
	}
	if err := s.OnStop(nilCtx); err == nil {
		t.Fatal("expected nil OnStop ctx rejected")
	}
	if _, err := s.Load(nilCtx); err == nil {
		t.Fatal("expected nil Load ctx rejected")
	}
	if _, err := s.Watch(nilCtx); err == nil {
		t.Fatal("expected nil Watch ctx rejected")
	}
	if _, err := s.Load(t.Context()); err == nil || !strings.Contains(err.Error(), "max size") {
		t.Fatalf("expected max size error, got %v", err)
	}
}

func TestDefaultOnErrorLogsViaSlogAndCoalescesLatestEvent(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prev)

	fc := &fakeConfigClient{content: `{"version":1,"maxItems":10}`}
	s, err := New(
		WithDataID("app.json"),
		WithVersionParser(parseVersion),
		WithValidator(validateCfg),
		WithClient(fc),
	)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := s.Watch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.OnStop(t.Context()) }()
	<-ch

	// Invalid reload must log via default slog handler.
	fc.push(`{"version":2,"maxItems":-1}`)
	if !strings.Contains(logBuf.String(), "reload failed") {
		t.Fatalf("expected default slog error log, got: %s", logBuf.String())
	}

	// Push 20 updates without reading; dispatcher thread must not block and latest wins.
	for i := 3; i <= 22; i++ {
		fc.push(fmt.Sprintf(`{"version":%d,"maxItems":%d}`, i, i))
	}
	select {
	case ev := <-ch:
		want := `{"version":22,"maxItems":22}`
		if string(ev.Data) != want {
			t.Fatalf("expected coalesced latest event %s, got %s", want, ev.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out reading coalesced event")
	}
}

func TestEnsureClientSingleflight(t *testing.T) {
	var created atomic.Int32
	gate := make(chan struct{})
	fc := &fakeConfigClient{content: `{"version":1,"maxItems":10}`}
	s, err := New(
		WithDataID("app.json"),
		WithInitTimeout(2*time.Second),
		withClientFactory(func() (configClient, error) {
			created.Add(1)
			<-gate
			return fc, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("load panic: %v", r)
				}
			}()
			_, err := s.Load(t.Context())
			errs <- err
		})
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Load failed: %v", err)
		}
	}
	if got := created.Load(); got != 1 {
		t.Fatalf("expected singleflight factory to run once, got %d", got)
	}
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if !fc.closed {
		t.Fatal("owned client not closed on OnStop")
	}
}
