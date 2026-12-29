package testkit_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestDistributedTestkit_ContractErrorKind(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", contract.NewError(contract.KindConflict, "", "exists"))
	testkit.AssertContractErrorKind(t, err, contract.KindConflict)
}

func TestDistributedTestkit_MemoryBroker(t *testing.T) {
	spitest.TestBroker(t, func(t *testing.T) (spi.Publisher, spi.Subscriber) {
		b, err := testkit.NewMemoryBroker()
		if err != nil {
			t.Fatal(err)
		}
		return b, b
	})
}

func TestDistributedTestkit_ConsumerGroups(t *testing.T) {
	b, err := testkit.NewMemoryBroker()
	if err != nil {
		t.Fatal(err)
	}
	const total = 8
	for i := range total {
		if err := b.Publish(t.Context(), spi.Message{Topic: "orders", ID: fmt.Sprintf("m-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	subCtx, stop := context.WithCancel(ctx)
	defer stop()

	var (
		mu       sync.Mutex
		groupA   = map[string]int{}
		groupB   = map[string]int{}
		aCount   atomic.Int32
		bCount   atomic.Int32
		bothDone = make(chan struct{}, 1)
		wg       sync.WaitGroup
	)
	checkDone := func() {
		if aCount.Load() == total && bCount.Load() == total {
			select {
			case bothDone <- struct{}{}:
			default:
			}
		}
	}
	startMember := func(group string, seen map[string]int, counter *atomic.Int32) {
		wg.Go(func() {
			err := b.SubscribeDelivery(subCtx, "orders", func(ctx context.Context, d spi.Delivery) error {
				mu.Lock()
				seen[d.Message().ID]++
				mu.Unlock()
				counter.Add(1)
				checkDone()
				return d.Ack(ctx)
			}, spi.WithConsumerGroup(group))
			if err != nil {
				t.Errorf("group %s: %v", group, err)
			}
		})
	}
	startMember("alpha", groupA, &aCount)
	startMember("alpha", groupA, &aCount)
	startMember("beta", groupB, &bCount)

	select {
	case <-bothDone:
		// Wait briefly to detect duplicate deliveries across competing group members.
		time.Sleep(25 * time.Millisecond)
		stop()
	case <-ctx.Done():
		stop()
		wg.Wait()
		t.Fatalf("incomplete delivery: alpha=%d beta=%d", aCount.Load(), bCount.Load())
	}
	wg.Wait()

	if len(groupA) != total || len(groupB) != total {
		t.Fatalf("fan-out mismatch: len(alpha)=%d len(beta)=%d, want %d", len(groupA), len(groupB), total)
	}
	for id, n := range groupA {
		if n != 1 {
			t.Fatalf("competing group alpha delivered %s %d times, want 1", id, n)
		}
	}
	for id, n := range groupB {
		if n != 1 {
			t.Fatalf("group beta delivered %s %d times, want 1", id, n)
		}
	}
}

func TestDistributedTestkit_ConcurrencyPool(t *testing.T) {
	b, err := testkit.NewMemoryBroker()
	if err != nil {
		t.Fatal(err)
	}
	const (
		workers = 4
		total   = 8
	)
	for i := range total {
		if err := b.Publish(t.Context(), spi.Message{Topic: "jobs", ID: fmt.Sprintf("j-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	subCtx, stop := context.WithCancel(ctx)
	defer stop()

	var (
		active  atomic.Int32
		maxSeen atomic.Int32
		handled atomic.Int32
		allFour = make(chan struct{})
		once    sync.Once
		allDone = make(chan struct{}, 1)
	)
	done := make(chan error, 1)
	go func() {
		done <- b.SubscribeDelivery(subCtx, "jobs", func(ctx context.Context, d spi.Delivery) error {
			cur := active.Add(1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur == workers {
				once.Do(func() { close(allFour) })
			}
			select {
			case <-allFour:
			case <-ctx.Done():
			}
			active.Add(-1)
			if handled.Add(1) == total {
				select {
				case allDone <- struct{}{}:
				default:
				}
			}
			return d.Ack(ctx)
		}, spi.WithConsumerGroup("pool"), spi.WithConcurrency(workers))
	}()

	select {
	case <-allDone:
		stop()
	case <-ctx.Done():
		stop()
		<-done
		t.Fatalf("concurrency pool did not finish: handled=%d maxSeen=%d", handled.Load(), maxSeen.Load())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := maxSeen.Load(); got != workers {
		t.Fatalf("max concurrent handlers = %d, want %d", got, workers)
	}
}

func TestDistributedTestkit_RedeliveryBackoffAndDeadLetter(t *testing.T) {
	b, err := testkit.NewMemoryBroker(
		testkit.WithMaxRedelivery(2),
		testkit.WithRedeliveryBackoff(5*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(t.Context(), spi.Message{Topic: "dlq", ID: "poison"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	subCtx, stop := context.WithCancel(ctx)
	defer stop()

	var attempts atomic.Int32
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- b.SubscribeDelivery(subCtx, "dlq", func(ctx context.Context, d spi.Delivery) error {
			attempts.Add(1)
			return d.Nack(ctx, true)
		}, spi.WithConsumerGroup("retry-g"))
	}()

	deadline := time.Now().Add(time.Second)
	for len(b.DeadLetters("dlq")) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	elapsed := time.Since(start)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("delivery attempts = %d, want 3 (1 initial + 2 redeliveries)", got)
	}
	if elapsed < 12*time.Millisecond {
		t.Fatalf("redelivery backoff did not wait: elapsed=%s", elapsed)
	}
	dl := b.DeadLetters("dlq")
	if len(dl) != 1 || dl[0].ID != "poison" {
		t.Fatalf("dead letters = %+v, want [poison]", dl)
	}
}

func TestDistributedTestkit_BoundedHistory(t *testing.T) {
	for _, o := range []testkit.MemoryBrokerOption{
		nil,
		testkit.WithMaxHistory(0),
		testkit.WithMaxRedelivery(0),
		testkit.WithRedeliveryBackoff(0),
		testkit.WithFailTopicOnce("", nil),
	} {
		if b, err := testkit.NewMemoryBroker(o); err == nil || b != nil {
			t.Fatal("invalid option accepted")
		}
	}
	fail := errors.New("offline")
	b, err := testkit.NewMemoryBroker(testkit.WithMaxHistory(2), testkit.WithFailTopicOnce("a", fail))
	if err != nil {
		t.Fatal(err)
	}
	m := spi.Message{Topic: "a", Headers: map[string]string{"x": "y"}, Payload: []byte("ok")}
	if err = b.Publish(t.Context(), m); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	b.AssertPublishedCount(t, "a", 0)
	for i := range 3 {
		m.ID = fmt.Sprint(i)
		if err = b.Publish(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	m.Payload[0] = 'z'
	m.Headers["x"] = "bad"
	b.AssertPublishedCount(t, "a", 2)
	got := b.Published("a")
	if got[0].ID != "1" || string(got[1].Payload) != "ok" {
		t.Fatal(got)
	}
	got[0].Payload[1] = 'z'
	got[0].Headers["x"] = "bad"
	if fresh := b.Published("a")[0]; string(fresh.Payload) != "ok" || fresh.Headers["x"] != "y" {
		t.Fatal(fresh)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(b.Publish(ctx, m), context.Canceled) {
		t.Fatal("canceled publish accepted")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 25 {
				if err := b.Publish(t.Context(), m); err != nil {
					t.Error(err)
				}
				b.Published("a")
			}
		})
	}
	wg.Wait()
	b.AssertPublishedCount(t, "a", 2)
}

func TestDistributedTestkit_Settlement(t *testing.T) {
	b, err := testkit.NewMemoryBroker()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "2"} {
		if err := b.Publish(t.Context(), spi.Message{Topic: "t", ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	n := 0
	err = b.SubscribeDelivery(ctx, "t", func(ctx context.Context, d spi.Delivery) error {
		n++
		if d.Message().ID != fmt.Sprint(n) {
			t.Fatal("settled twice")
		}
		if err := d.Ack(ctx); err != nil {
			t.Fatal(err)
		}
		if err := d.Nack(ctx, true); err != nil {
			t.Fatal(err)
		}
		if n == 2 {
			cancel()
		}
		return nil
	})
	if n != 2 || err != nil {
		t.Fatal(n, err)
	}
}

func TestDistributedTestkit_UnsettledNotAutoAcked(t *testing.T) {
	b, err := testkit.NewMemoryBroker()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(t.Context(), spi.Message{Topic: "t", ID: "1"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = b.SubscribeDelivery(ctx, "t", func(context.Context, spi.Delivery) error {
		return nil
	})
	if err == nil {
		t.Fatal("unsettled delivery was silently auto-acked")
	}
}

func TestDistributedTestkit_ReplayAndAssertions(t *testing.T) {
	zero := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rc := testkit.NewReplayController(zero)
	err := errors.New("retry")
	rc.ScriptErrors("send", err, nil, err)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() { rc.Advance(time.Second); _ = rc.Now() })
	}
	wg.Wait()
	if !rc.Now().Equal(zero.Add(32*time.Second)) ||
		rc.NextError("other") != nil ||
		!errors.Is(rc.NextError("send"), err) ||
		rc.NextError("send") != nil ||
		!errors.Is(rc.NextError("send"), err) ||
		rc.NextError("send") != nil {
		t.Fatal("replay drift")
	}
	testkit.AssertOutboxPendingCount(t, func(context.Context) (int, error) { return 3, nil }, 3)
	testkit.AssertOutboxDeadLettered(t, []string{"a", "b"}, "a")
	seen := map[string]bool{}
	testkit.AssertInboxIdempotent(t, func(_ context.Context, key string) (bool, error) {
		dup := seen[key]
		seen[key] = true
		return dup, nil
	}, "once")
}

type observerTB struct {
	testing.TB
	failed bool
}

func (p *observerTB) Fatalf(string, ...any) { p.failed = true }

func TestDistributedTestkit_TraceMustIdentifyChild(t *testing.T) {
	p := &observerTB{TB: t}
	parent := testkit.RecordedSpan{TraceID: "trace", SpanID: "parent"}
	for _, child := range []testkit.RecordedSpan{
		{TraceID: "trace", ParentID: "parent"},
		{TraceID: "trace", ParentID: "parent", SpanID: "parent"},
		{TraceID: "other", ParentID: "parent", SpanID: "child"},
		{TraceID: "trace", ParentID: "other", SpanID: "child"},
	} {
		p.failed = false
		testkit.AssertSpanTracePropagation(p, parent, child)
		if !p.failed {
			t.Errorf("invalid child accepted %+v", child)
		}
	}
}
