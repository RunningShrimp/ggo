package spi_test

import (
	"context"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

type sampleLease uint64

func (l sampleLease) Token() uint64                   { return uint64(l) }
func (sampleLease) Renew(ctx context.Context) error   { return ctx.Err() }
func (sampleLease) Release(ctx context.Context) error { return ctx.Err() }
func (sampleLease) Lost() <-chan struct{}             { return nil }

type sampleLocker struct{}

func (sampleLocker) Acquire(ctx context.Context, key string, ttl time.Duration) (spi.Lease, bool, error) {
	return sampleLease(7), true, ctx.Err()
}

type sampleMessage struct{ msg spi.Message }

func (m sampleMessage) Message() spi.Message                       { return m.msg }
func (sampleMessage) Ack(ctx context.Context) error                { return ctx.Err() }
func (sampleMessage) Nack(ctx context.Context, requeue bool) error { return ctx.Err() }

func TestSPICloudEventsAndLeaseContracts(t *testing.T) {
	now := time.Now()
	var d spi.Delivery = sampleMessage{spi.Message{ID: "id", Source: "orders", Type: "create", Subject: "ord", Time: now, ContentType: "application/json", TraceParent: "parent", Topic: "orders", Key: "key", IdempotencyKey: "key", Headers: map[string]string{"h": "v"}, Payload: []byte("msg")}}
	if m := d.Message(); m.ID != "id" || m.Time != now || m.Headers["h"] != "v" || m.TraceParent != "parent" {
		t.Fatalf("envelope %+v", m)
	}
	var l spi.Locker = sampleLocker{}
	if lease, ok, err := l.Acquire(t.Context(), "k", time.Minute); err != nil || !ok || lease.Token() != 7 || lease.Lost() != nil {
		t.Fatalf("lease %v %v %v", lease, ok, err)
	}
	var opts spi.SubscribeOptions
	for _, opt := range []spi.SubscribeOption{spi.WithConsumerGroup("  g  "), spi.WithConcurrency(2), spi.WithPrefetch(4)} {
		if err := opt(&opts); err != nil {
			t.Fatal(err)
		}
	}
	want := spi.SubscribeOptions{ConsumerGroup: "g", Concurrency: 2, Prefetch: 4}
	if opts != want {
		t.Fatalf("opts = %+v, want %+v", opts, want)
	}
	errGroup := spi.WithConsumerGroup(" ")(&opts)
	errConc := spi.WithConcurrency(0)(&opts)
	errPrefetch := spi.WithPrefetch(-1)(&opts)
	if errGroup == nil || errConc == nil || errPrefetch == nil || opts != want {
		t.Fatalf("invalid option accepted or mutated opts: %v %v %v %+v", errGroup, errConc, errPrefetch, opts)
	}
	if errGroup.Error() == errConc.Error() || errConc.Error() == errPrefetch.Error() {
		t.Fatalf("expected distinct per-option errors, got %q %q %q", errGroup, errConc, errPrefetch)
	}
	addr := host.EndpointAddr{Protocol: "grpc", Addr: "localhost:9090", Metadata: map[string]string{"zone": "a"}}
	if addr.Metadata["zone"] != "a" {
		t.Fatal("metadata lost")
	}
}

func TestIsolationLevelAndOptions(t *testing.T) {
	cases := []struct {
		lvl  spi.IsolationLevel
		want string
	}{
		{spi.IsolationDefault, "Default"},
		{spi.IsolationReadUncommitted, "Read Uncommitted"},
		{spi.IsolationReadCommitted, "Read Committed"},
		{spi.IsolationWriteCommitted, "Write Committed"},
		{spi.IsolationRepeatableRead, "Repeatable Read"},
		{spi.IsolationSnapshot, "Snapshot"},
		{spi.IsolationSerializable, "Serializable"},
		{spi.IsolationLinearizable, "Linearizable"},
		{spi.IsolationLevel(99), "IsolationLevel(99)"},
	}
	for _, tc := range cases {
		if got := tc.lvl.String(); got != tc.want {
			t.Errorf("IsolationLevel(%d).String() = %q, want %q", tc.lvl, got, tc.want)
		}
	}
	var opts spi.TxOptions
	if err := spi.WithIsolation(spi.IsolationSerializable)(&opts); err != nil {
		t.Fatalf("valid WithIsolation failed: %v", err)
	}
	if opts.Isolation != spi.IsolationSerializable {
		t.Fatalf("Isolation = %v, want Serializable", opts.Isolation)
	}
	for _, bad := range []spi.IsolationLevel{-1, spi.IsolationLinearizable + 1} {
		err := spi.WithIsolation(bad)(&opts)
		if err == nil || err.Error() != "spi: invalid isolation level" {
			t.Fatalf("WithIsolation(%d) = %v, want invalid isolation level", bad, err)
		}
	}
	if opts.Isolation != spi.IsolationSerializable {
		t.Fatalf("invalid WithIsolation mutated opts: %v", opts.Isolation)
	}
}
