package outbox_test

import (
	"context"
	"errors"
	"net"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/outbox"
)

type publishFunc func(context.Context, spi.Message) error

func (f publishFunc) Publish(c context.Context, m spi.Message) error { return f(c, m) }

type repository struct {
	outbox.Store
	batch       []outbox.Record
	now         time.Time
	acks        atomic.Int32
	retry, dead atomic.Int32
}

func (r *repository) Claim(ctx context.Context, req outbox.ClaimRequest) ([]outbox.Record, error) {
	if req.OwnerID == "" || req.LeaseTTL != 30*time.Second || req.Limit != 32 {
		return nil, errors.New("bad default claim")
	}
	return r.batch, ctx.Err()
}
func (r *repository) MarkPublished(c context.Context, id, owner string, at time.Time) error {
	if _, ok := c.Deadline(); !ok || c.Err() != nil || owner == "" {
		return errors.New("unbounded or cancelled ack")
	}
	r.acks.Add(1)
	return nil
}
func (r *repository) MarkDeadLetter(_ context.Context, id, owner string, n int, msg string, at time.Time) error {
	if msg == "" || n != 3 || id != "poison" {
		return errors.New("bad dead letter")
	}
	r.dead.Add(1)
	return nil
}
func (r *repository) Reschedule(_ context.Context, id, owner string, n int, at time.Time, msg string) error {
	if n != 2 || msg == "" || !at.Equal(r.now.Add(time.Second/2)) {
		return errors.New("bad retry")
	}
	r.retry.Add(1)
	return nil
}
func relay(t *testing.T, s *repository, f publishFunc, opts ...outbox.RelayOption) *outbox.Relay {
	t.Helper()
	r, e := outbox.NewRelay(append([]outbox.RelayOption{outbox.WithStore(s), outbox.WithPublisher(f)}, opts...)...)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestOutboxRelay_PoisonPillDoesNotBlockBatch(t *testing.T) {
	now := time.Now()
	m := outbox.Record{ID: "ok", Topic: "orders", Key: "entity", EventType: "paid", Subject: "s", Source: "/go", TraceParent: "tp", CreatedAt: now, IdempotencyKey: "k", ContentType: "application/json", Headers: map[string]string{"a": "b"}, Payload: []byte("{}")}
	s := &repository{now: now, batch: []outbox.Record{{ID: "poison", Attempts: 2, MaxAttempts: 3}, {ID: "retry", Attempts: 1}, m}}
	var callback atomic.Int32
	r := relay(t, s, func(ctx context.Context, msg spi.Message) error {
		if msg.ID == "poison" {
			panic("bad")
		}
		if msg.ID == "retry" {
			return errors.New("retry")
		}
		if !reflect.DeepEqual(msg, spi.Message{ID: "ok", Topic: "orders", Key: "entity", Type: "paid", Subject: "s", Source: "/go", TraceParent: "tp", Time: now, IdempotencyKey: "k", ContentType: "application/json", Headers: m.Headers, Payload: m.Payload}) {
			return errors.New("envelope mismatch")
		}
		return nil
	}, outbox.WithClock(func() time.Time { return now }), outbox.WithRand(func(n int64) int64 { return n / 2 }), outbox.WithConcurrency(2), outbox.WithOnDeadLetter(func(context.Context, outbox.Record, error) { callback.Add(1); panic("hook") }))
	p, n, d, err := r.Flush(t.Context())
	if err != nil || p != 1 || n != 1 || d != 1 || s.acks.Load() != 1 || s.retry.Load() != 1 || s.dead.Load() != 1 || callback.Load() != 1 {
		t.Fatalf("%d %d %d %v", p, n, d, err)
	}
}
func TestOutboxRelay_AckUsesWithoutCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &repository{batch: []outbox.Record{{ID: "done"}}}
	r := relay(t, s, func(context.Context, spi.Message) error { cancel(); return nil })
	if n, _, _, e := r.Flush(ctx); e != nil || n != 1 || s.acks.Load() != 1 {
		t.Fatalf("ack: %d %v", n, e)
	}
}
func TestOutboxRelay_GracefulDrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start, finish := make(chan struct{}), make(chan struct{})
	s := &repository{batch: []outbox.Record{{ID: "done"}}}
	r := relay(t, s, func(c context.Context, m spi.Message) error {
		close(start)
		select {
		case <-finish:
			return c.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	w, err := r.AsTransport("orders", time.Second)
	if err != nil || w.Role() != host.RoleWorker {
		t.Fatalf("transport %v", err)
	}
	done := make(chan error, 2)
	go func() { done <- w.Serve(ctx) }()
	select {
	case <-start:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { done <- w.Drain(ctx) }()
	select {
	case e := <-done:
		t.Fatalf("early exit: %v", e)
	case <-time.After(10 * time.Millisecond):
	}
	close(finish)
	for range 2 {
		select {
		case e := <-done:
			if e != nil {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if s.acks.Load() != 1 {
		t.Fatal("missing ack")
	}
}

func TestRelayValidation(t *testing.T) {
	for _, opt := range []outbox.RelayOption{nil, outbox.WithLogger(nil), outbox.WithBatchSize(1001), outbox.WithConcurrency(33), outbox.WithLeaseTTL(9 * time.Second), outbox.WithRand(nil), outbox.WithClock(nil), outbox.WithPublisher(nil)} {
		if _, err := outbox.NewRelay(outbox.WithStore(&repository{}), outbox.WithPublisher(publishFunc(func(context.Context, spi.Message) error { return nil })), opt); err == nil {
			t.Error("invalid option")
		}
	}
	if _, err := outbox.NewRelay(outbox.WithStore(&repository{}), outbox.WithPublisher(publishFunc(func(context.Context, spi.Message) error { return nil })), outbox.WithPublishTimeout(6*time.Second), outbox.WithAckTimeout(5*time.Second), outbox.WithLeaseTTL(10*time.Second)); err == nil {
		t.Error("publish + ack > ttl accepted")
	}
}

func TestOutboxRelay_CancelDoesNotBurnAttempts(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  func(context.Context) error
	}{
		{"ctx-wrapped", func(c context.Context) error { return errors.Join(errors.New("aborted"), c.Err()) }},
		{"non-ctx-net-closed", func(context.Context) error { return net.ErrClosed }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			s := &repository{batch: []outbox.Record{{ID: "c1", Attempts: 0, MaxAttempts: 1}}}
			r := relay(t, s, func(c context.Context, _ spi.Message) error {
				cancel()
				return tc.err(c)
			})
			p, n, d, err := r.Flush(ctx)
			if !errors.Is(err, context.Canceled) || p != 0 || n != 0 || d != 0 || s.retry.Load() != 0 || s.dead.Load() != 0 {
				t.Fatalf("cancel burned attempt: p=%d n=%d d=%d retry=%d dead=%d err=%v", p, n, d, s.retry.Load(), s.dead.Load(), err)
			}
		})
	}
}

type queuedRepo struct {
	outbox.Store
	calls  atomic.Int32
	second chan struct{}
}

func (q *queuedRepo) Claim(context.Context, outbox.ClaimRequest) ([]outbox.Record, error) {
	switch q.calls.Add(1) {
	case 1:
		return []outbox.Record{{ID: "b1"}, {ID: "b2"}}, nil
	case 2:
		close(q.second)
		return nil, nil
	default:
		return nil, nil
	}
}

func (q *queuedRepo) MarkPublished(context.Context, string, string, time.Time) error { return nil }

func TestOutboxRelay_FullBatchLoopsImmediately(t *testing.T) {
	q := &queuedRepo{second: make(chan struct{})}
	r, err := outbox.NewRelay(
		outbox.WithStore(q),
		outbox.WithPublisher(publishFunc(func(context.Context, spi.Message) error { return nil })),
		outbox.WithBatchSize(2),
		outbox.WithPollInterval(5*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	select {
	case <-q.second:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Relay.Run slept instead of looping immediately after full batch")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned %v", err)
	}
}

type ownerCaptureRepo struct {
	outbox.Store
	owners []string
	acks   []string
}

func (o *ownerCaptureRepo) Claim(_ context.Context, req outbox.ClaimRequest) ([]outbox.Record, error) {
	o.owners = append(o.owners, req.OwnerID)
	return []outbox.Record{{ID: "r1"}}, nil
}

func (o *ownerCaptureRepo) MarkPublished(_ context.Context, _, owner string, _ time.Time) error {
	o.acks = append(o.acks, owner)
	return nil
}

func TestOutboxRelay_UniqueOwnerPerClaim(t *testing.T) {
	repo := &ownerCaptureRepo{}
	r, err := outbox.NewRelay(
		outbox.WithStore(repo),
		outbox.WithOwnerID("relay-a"),
		outbox.WithPublisher(publishFunc(func(context.Context, spi.Message) error { return nil })),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repo.owners) != 2 || repo.owners[0] == repo.owners[1] || repo.owners[0] != repo.acks[0] || repo.owners[1] != repo.acks[1] {
		t.Fatalf("per-claim fencing owners invalid: owners=%v acks=%v", repo.owners, repo.acks)
	}
}

func TestOutboxRelay_RejectsEmptyOrWhitespaceOwnerID(t *testing.T) {
	pub := publishFunc(func(context.Context, spi.Message) error { return nil })
	for _, owner := range []string{"", "   ", "\t\n"} {
		if _, err := outbox.NewRelay(
			outbox.WithStore(&repository{}),
			outbox.WithPublisher(pub),
			outbox.WithOwnerID(owner),
		); err == nil {
			t.Fatalf("expected error for owner ID %q", owner)
		}
	}
}
