package testkit

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

func require(t testingTB, valid bool, message string, args ...any) {
	t.Helper()
	if !valid {
		t.Fatalf(message, args...)
	}
}

type RPCClient struct{ call spi.Invoker }

func NewRPCClient(t testing.TB, inv spi.Invoker) *RPCClient {
	t.Helper()
	require(t, inv != nil, "testkit: missing invoker")
	return &RPCClient{inv}
}
func (c *RPCClient) Call(ctx context.Context, meta *spi.CallMeta, req any) (any, error) {
	return c.call(ctx, meta, req)
}
func AssertContractErrorKind(t testing.TB, err error, want contract.ErrorKind) {
	t.Helper()
	ce, ok := errors.AsType[*contract.Error](err)
	require(t, ok && ce.Kind() == want, "got %v, want contract error %v", err, want)
}

type MemoryBrokerOption func(*MemoryBroker) error
type MemoryBroker struct {
	mu          sync.Mutex
	max, offset int
	history     []spi.Message
	changed     chan struct{}
	fail        map[string]error
}

func WithFailTopicOnce(topic string, err error) MemoryBrokerOption {
	return contract.CheckedOption(topic != "" && err != nil, "invalid fault", func(b *MemoryBroker) { b.fail[topic] = err })
}
func WithMaxHistory(n int) MemoryBrokerOption {
	return contract.CheckedOption(n > 0, "invalid history size", func(b *MemoryBroker) { b.max = n })
}
func NewMemoryBroker(opts ...MemoryBrokerOption) (*MemoryBroker, error) {
	b := &MemoryBroker{max: 256, changed: make(chan struct{}), fail: map[string]error{}}
	if err := contract.ApplyOptions(b, opts, "testkit: nil option"); err != nil {
		return nil, err
	}
	return b, nil
}
func clone(m spi.Message) spi.Message {
	m.Headers, m.Payload = maps.Clone(m.Headers), slices.Clone(m.Payload)
	return m
}
func (b *MemoryBroker) Publish(ctx context.Context, m spi.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.fail[m.Topic]; err != nil {
		delete(b.fail, m.Topic)
		return err
	}
	if len(b.history) == b.max {
		b.history = slices.Delete(b.history, 0, 1)
		b.offset++
	}
	b.history = append(b.history, clone(m))
	close(b.changed)
	b.changed = make(chan struct{})
	return nil
}
func (b *MemoryBroker) Published(topic string) (out []spi.Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.history {
		if m.Topic == topic {
			out = append(out, clone(m))
		}
	}
	return out
}
func (b *MemoryBroker) AssertPublishedCount(t testing.TB, topic string, want int) {
	t.Helper()
	n := len(b.Published(topic))
	require(t, n == want, "%s published %d, want %d", topic, n, want)
}

type delivery struct {
	msg     spi.Message
	once    sync.Once
	settled atomic.Bool
	retry   atomic.Bool
}

func (d *delivery) Message() spi.Message          { return clone(d.msg) }
func (d *delivery) Ack(ctx context.Context) error { return d.Nack(ctx, false) }
func (d *delivery) Nack(ctx context.Context, requeue bool) error {
	if ctx.Err() == nil {
		d.once.Do(func() {
			d.retry.Store(requeue)
			d.settled.Store(true)
		})
	}
	return ctx.Err()
}
func (b *MemoryBroker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error {
	return b.SubscribeDelivery(ctx, topic, func(ctx context.Context, d spi.Delivery) error {
		if err := fn(ctx, d.Message()); err != nil {
			return err
		}
		return d.Ack(ctx)
	})
}

// SubscribeDelivery reads retained history serially. Handlers must settle each delivery via Ack or Nack.
func (b *MemoryBroker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error {
	if err := contract.ApplyOptions(&spi.SubscribeOptions{}, opts, "nil subscribe option"); err != nil {
		return err
	}
	for i := 0; ctx.Err() == nil; {
		b.mu.Lock()
		i = max(i, b.offset)
		batch, changed := slices.Clone(b.history[i-b.offset:]), b.changed
		b.mu.Unlock()
		for _, m := range batch {
			i++
			if m.Topic != topic {
				continue
			}
			for ctx.Err() == nil {
				d := &delivery{msg: m}
				if err := fn(ctx, d); err != nil {
					return err
				}
				if ctx.Err() != nil {
					return nil
				}
				if !d.settled.Load() {
					return errors.New("testkit: delivery handler returned without Ack or Nack")
				}
				if !d.retry.Load() {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
	return nil
}

func AssertOutboxPendingCount(t testing.TB, countFn func(context.Context) (int, error), want int) {
	t.Helper()
	n, err := countFn(t.Context())
	require(t, err == nil && n == want, "pending %d (%v), want %d", n, err, want)
}
func AssertOutboxDeadLettered(t testing.TB, ids []string, wantID string) {
	t.Helper()
	require(t, slices.Contains(ids, wantID), "%s not dead-lettered: %v", wantID, ids)
}
func AssertInboxIdempotent(t testing.TB, markSeen func(context.Context, string) (bool, error), key string) {
	t.Helper()
	for _, want := range []bool{false, true} {
		got, err := markSeen(t.Context(), key)
		require(t, err == nil && got == want, "%q duplicate %v (%v), want %v", key, got, err, want)
	}
}

type RecordedSpan struct {
	Name, TraceID, SpanID, ParentID string
	Attributes                      map[string]string
	Error                           bool
}

func AssertSpanExists(t testing.TB, spans []RecordedSpan, name string) RecordedSpan {
	t.Helper()
	for _, s := range spans {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("missing span %q", name)
	return RecordedSpan{}
}
func AssertSpanTracePropagation(t testing.TB, parent, child RecordedSpan) {
	t.Helper()
	linked := parent.TraceID != "" && parent.TraceID == child.TraceID && parent.SpanID != "" && child.ParentID == parent.SpanID
	require(t, linked && child.SpanID != "" && child.SpanID != parent.SpanID, "broken trace %s -> %s", parent.Name, child.Name)
}

type ReplayController struct {
	mu     sync.Mutex
	now    time.Time
	script map[string][]error
}

func NewReplayController(start time.Time) *ReplayController {
	return &ReplayController{now: start, script: map[string][]error{}}
}
func (rc *ReplayController) Now() time.Time { rc.mu.Lock(); defer rc.mu.Unlock(); return rc.now }
func (rc *ReplayController) Advance(d time.Duration) {
	rc.mu.Lock()
	rc.now = rc.now.Add(d)
	rc.mu.Unlock()
}
func (rc *ReplayController) ScriptErrors(op string, errs ...error) {
	rc.mu.Lock()
	rc.script[op] = slices.Clone(errs)
	rc.mu.Unlock()
}
func (rc *ReplayController) NextError(op string) error {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if seq := rc.script[op]; len(seq) > 0 {
		rc.script[op] = seq[1:]
		return seq[0]
	}
	return nil
}
