package nacosx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClient struct {
	closed  atomic.Int32
	onClose func()
}

func (c *fakeClient) CloseClient() {
	c.closed.Add(1)
	if c.onClose != nil {
		c.onClose()
	}
}

func TestTimeoutMsClampsSubMillisecond(t *testing.T) {
	if got := TimeoutMs(500 * time.Microsecond); got != 1 {
		t.Fatalf("TimeoutMs(500us) = %d, want 1", got)
	}
	if got := TimeoutMs(150 * time.Millisecond); got != 150 {
		t.Fatalf("TimeoutMs(150ms) = %d, want 150", got)
	}
}

func TestDefaultClientConfigAppliesTempDirs(t *testing.T) {
	cc := DefaultClientConfig("prod", 2*time.Second, nil)
	if cc.NamespaceId != "prod" || cc.TimeoutMs != 2000 || !cc.NotLoadCacheAtStart {
		t.Fatalf("unexpected defaults: %+v", cc)
	}
	wantCache := filepath.Join(os.TempDir(), "ggo-nacos", "cache")
	wantLog := filepath.Join(os.TempDir(), "ggo-nacos", "log")
	if cc.CacheDir != wantCache || cc.LogDir != wantLog {
		t.Fatalf("unexpected dirs: cache=%q log=%q", cc.CacheDir, cc.LogDir)
	}
}

func TestClientInitSingleflightCoalescing(t *testing.T) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	stopped := false
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	want := &fakeClient{}

	ci := NewClientInit("test", 2*time.Second, &mu, &wg, &stopped, nil, func() (*fakeClient, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return want, nil
	})

	const callers = 4
	results := make([]*fakeClient, callers)
	errs := make([]error, callers)
	var cwg sync.WaitGroup
	for i := range callers {
		cwg.Go(func() {
			defer func() { _ = recover() }()
			results[i], errs[i] = ci.Ensure(t.Context())
		})
	}
	<-entered
	time.Sleep(15 * time.Millisecond)
	close(release)
	cwg.Wait()
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("factory calls = %d, want 1", got)
	}
	for i := range callers {
		if errs[i] != nil || results[i] != want {
			t.Fatalf("caller %d got (%v, %v), want (%v, nil)", i, results[i], errs[i], want)
		}
	}
	ci.CloseOwned()
	if want.closed.Load() != 1 {
		t.Fatalf("CloseClient calls = %d, want 1", want.closed.Load())
	}
}

func TestClientInitAbandonedClosesLateClient(t *testing.T) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	stopped := false
	entered := make(chan struct{})
	release := make(chan struct{})
	closed := make(chan struct{})
	late := &fakeClient{onClose: func() { close(closed) }}

	ci := NewClientInit("test", 2*time.Second, &mu, &wg, &stopped, nil, func() (*fakeClient, error) {
		close(entered)
		<-release
		return late, nil
	})

	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	var cwg sync.WaitGroup
	cwg.Go(func() {
		defer func() { _ = recover() }()
		_, err := ci.Ensure(ctx)
		errCh <- err
	})
	<-entered
	cancel()
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "init timeout") {
		t.Fatalf("expected init timeout error, got %v", err)
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned late client was not closed")
	}
	cwg.Wait()
	wg.Wait()
	if late.closed.Load() != 1 {
		t.Fatalf("late client closed %d times, want 1", late.closed.Load())
	}
}

func TestClientInitPanicRecovery(t *testing.T) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	stopped := false
	ci := NewClientInit("test", time.Second, &mu, &wg, &stopped, nil, func() (*fakeClient, error) {
		panic("boom")
	})
	_, err := ci.Ensure(t.Context())
	wg.Wait()
	if err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("expected panic error, got %v", err)
	}
}

func TestClientInitCloseOwnedSkipsInjected(t *testing.T) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	stopped := false
	injected := &fakeClient{}
	ci := NewClientInit("test", time.Second, &mu, &wg, &stopped, injected, func() (*fakeClient, error) {
		t.Fatal("factory must not run when client is injected")
		return nil, nil
	})
	got, err := ci.Ensure(t.Context())
	if err != nil || got != injected {
		t.Fatalf("Ensure got (%v, %v), want (%v, nil)", got, err, injected)
	}
	ci.CloseOwned()
	if injected.closed.Load() != 0 {
		t.Fatalf("injected client was closed %d times, want 0", injected.closed.Load())
	}
}
