package testkit_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestDistributedTestkit_RPC(t *testing.T) {
	c := testkit.NewRPCClient(t, func(ctx context.Context, m *spi.CallMeta, req any) (any, error) {
		if ctx != t.Context() || m.Operation != "charge" || req != "order" {
			t.Fatal("lost request")
		}
		return req, fmt.Errorf("wrapped: %w", contract.NewError(contract.KindConflict, "", "exists"))
	})
	v, err := c.Call(t.Context(), &spi.CallMeta{Operation: "charge"}, "order")
	if v != "order" {
		t.Fatal(v)
	}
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
func TestDistributedTestkit_BoundedHistory(t *testing.T) {
	for _, o := range []testkit.MemoryBrokerOption{nil, testkit.WithMaxHistory(0), testkit.WithFailTopicOnce("", nil)} {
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
	if !rc.Now().Equal(zero.Add(32*time.Second)) || rc.NextError("other") != nil || rc.NextError("send") != err || rc.NextError("send") != nil || rc.NextError("send") != err || rc.NextError("send") != nil {
		t.Fatal("replay drift")
	}
	testkit.AssertOutboxPendingCount(t, func(context.Context) (int, error) { return 3, nil }, 3)
	testkit.AssertOutboxDeadLettered(t, []string{"a", "b"}, "a")
	seen := map[string]bool{}
	testkit.AssertInboxIdempotent(t, func(_ context.Context, key string) (bool, error) { dup := seen[key]; seen[key] = true; return dup, nil }, "once")
}

type observerTB struct {
	testing.TB
	failed bool
}

func (p *observerTB) Fatalf(string, ...any) { p.failed = true }
func TestDistributedTestkit_TraceMustIdentifyChild(t *testing.T) {
	p := &observerTB{TB: t}
	parent := testkit.RecordedSpan{TraceID: "trace", SpanID: "parent"}
	for _, child := range []testkit.RecordedSpan{{TraceID: "trace", ParentID: "parent"}, {TraceID: "trace", ParentID: "parent", SpanID: "parent"}, {TraceID: "other", ParentID: "parent", SpanID: "child"}, {TraceID: "trace", ParentID: "other", SpanID: "child"}} {
		p.failed = false
		testkit.AssertSpanTracePropagation(p, parent, child)
		if !p.failed {
			t.Errorf("invalid child accepted %+v", child)
		}
	}
}
