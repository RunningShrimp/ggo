package kafkabroker

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

var _ host.Transport = (*Broker)(nil)
var _ spi.DeliverySubscriber = (*Broker)(nil)

func cluster(t *testing.T, partitions int32, topics ...string) *kfake.Cluster {
	t.Helper()
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(partitions, topics...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}
func newBroker(t *testing.T, opts ...Option) *Broker {
	t.Helper()
	b, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := b.OnStop(ctx); err != nil {
			t.Error(err)
		}
	})
	return b
}
func TestBroker(t *testing.T) {
	c := cluster(t, 1, "ggo.spitest", "ggo.spitest.delivery")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("orders"), WithClientOptions(kgo.FetchMaxWait(50*time.Millisecond)))
	spitest.TestBroker(t, func(*testing.T) (spi.Publisher, spi.Subscriber) { return b, b })
	spitest.TestComponentLifecycle(t, func(*testing.T) host.Component { return b.AsWorkerTransport() })
}

func TestKafkaOrderedAckCommit(t *testing.T) {
	c := cluster(t, 1, "orders")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("live"))
	orderedAck(t, b, "orders", func(want int64) {
		info := c.GroupInfo("live")
		if info == nil || info.Commits["orders"][0].Offset != want {
			t.Fatalf("durable offset want %d, got %+v", want, info)
		}
	})
}

func orderedAck(t *testing.T, b *Broker, topic string, check func(int64)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	for _, id := range []string{"1", "2", "3"} {
		if err := b.Publish(ctx, spi.Message{ID: id, Topic: topic, Key: "same", Payload: []byte(id)}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	err := b.SubscribeDelivery(ctx, topic, func(ctx context.Context, d spi.Delivery) error {
		m := d.Message()
		if m.Key != "same" || string(m.Payload) != m.ID {
			t.Errorf("bad message %+v", m)
		}
		got = append(got, m.ID)
		switch {
		case m.ID == "2" && len(got) == 2:
			return d.Nack(ctx, true)
		case m.ID == "3":
			return nil // no settlement: must not commit this offset
		default:
			return d.Ack(ctx)
		}
	}, spi.WithConcurrency(4), spi.WithPrefetch(16))
	if err == nil || ctx.Err() != nil || !slices.Equal(got, []string{"1", "2", "2", "3"}) {
		t.Fatalf("ordered attempts %v, err=%v ctx=%v", got, err, ctx.Err())
	}
	check(2)
	sub, stop := context.WithCancel(ctx)
	defer stop()
	got = nil
	err = b.SubscribeDelivery(sub, topic, func(ctx context.Context, d spi.Delivery) error {
		got = append(got, d.Message().ID)
		if err := d.Ack(ctx); err != nil {
			return err
		}
		stop()
		return nil
	})
	if err != nil || !slices.Equal(got, []string{"3"}) {
		t.Fatalf("resume from offset 2: got=%v err=%v", got, err)
	}
	check(3)
}

func TestKafkaBoundedPartitionConcurrency(t *testing.T) {
	c := cluster(t, 3, "events")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithMaxInFlight(2), WithClientOptions(kgo.RecordPartitioner(kgo.ManualPartitioner())))
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var records []*kgo.Record
	for p := range int32(3) {
		records = append(records, &kgo.Record{Topic: "events", Partition: p, Value: []byte("hello")})
	}
	if err := b.Client().ProduceSync(ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
	var active, total, acknowledged atomic.Int32
	two := make(chan struct{})
	sub, stop := context.WithCancel(ctx)
	defer stop()
	err := b.SubscribeDelivery(sub, "events", func(ctx context.Context, d spi.Delivery) error {
		n := active.Add(1)
		defer active.Add(-1)
		if n > 2 {
			t.Error("max in-flight exceeded")
		}
		switch total.Add(1) {
		case 1:
			select {
			case <-two:
			case <-ctx.Done():
				return ctx.Err()
			}
		case 2:
			close(two)
		}
		if err := d.Ack(ctx); err != nil {
			return err
		}
		if acknowledged.Add(1) == 3 {
			stop()
		}
		return nil
	}, spi.WithConcurrency(3))
	if err != nil || ctx.Err() != nil || total.Load() != 3 || acknowledged.Load() != 3 {
		t.Fatalf("partition concurrency: %v, %v, processed=%d", err, ctx.Err(), total.Load())
	}
}

func TestKafkaValidatesOptionsAndShutsDownProducer(t *testing.T) {
	for _, opt := range []Option{nil, WithName(""), WithBrokers(), WithBrokers(""), WithClientOptions(nil), WithMaxInFlight(0), WithProducerClient(nil), WithConsumerGroup(""), WithDLQTopic(""), WithLogger(nil)} {
		if _, err := New(WithBrokers("localhost:9092"), opt); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if _, err := New(); err == nil {
		t.Fatal("no brokers accepted")
	}
	c := cluster(t, 1, "orders")
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...))
	if err != nil {
		t.Fatal(err)
	}
	b := newBroker(t, WithProducerClient(cl))
	if b.Client() != cl || b.Health(t.Context()) != nil {
		t.Fatal("native handle not live")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err = b.Publish(canceled, spi.Message{Topic: "orders"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = b.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if cl.Context().Err() == nil {
		t.Fatal("producer still running")
	}
	if err = b.Publish(t.Context(), spi.Message{Topic: "orders"}); err == nil {
		t.Fatal("post-stop publish accepted")
	}
}

func TestKafkaSharesMaxInFlightAcrossSubscriptions(t *testing.T) {
	c := cluster(t, 1, "orders", "events")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithMaxInFlight(1))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan string, 2)
	finished := make(chan error, 2)
	resume := make(chan struct{})
	for _, topic := range []string{"orders", "events"} {
		if err := b.Publish(ctx, spi.Message{Topic: topic}); err != nil {
			t.Fatal(err)
		}
		go func() {
			sub, stop := context.WithCancel(ctx)
			defer stop()
			finished <- b.SubscribeDelivery(sub, topic, func(ctx context.Context, d spi.Delivery) error {
				started <- topic
				select {
				case <-resume:
				case <-ctx.Done():
					return ctx.Err()
				}
				defer stop()
				return d.Ack(ctx)
			}, spi.WithConsumerGroup(topic))
		}()
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-started:
	}
	select {
	case topic := <-started:
		t.Fatalf("second handler %s started while first blocked", topic)
	case <-time.After(120 * time.Millisecond):
	}
	close(resume)
	for range 2 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestKafkaDLQBeforeOffsetCommit(t *testing.T) {
	c := cluster(t, 1, "orders", "dead")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithDLQTopic("dead"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, id := range []string{"poison", "next"} {
		if err := b.Publish(ctx, spi.Message{Topic: "orders", ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	sub, stop := context.WithCancel(ctx)
	defer stop()
	if err := b.SubscribeDelivery(sub, "orders", func(ctx context.Context, d spi.Delivery) error {
		if d.Message().ID == "poison" {
			return d.Nack(ctx, false)
		}
		defer stop()
		return d.Ack(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if c.GroupInfo("kafka").Commits["orders"][0].Offset != 2 {
		t.Fatal("failed to advance offset")
	}
	var got spi.Message
	if err := b.Subscribe(ctx, "dead", func(_ context.Context, m spi.Message) error {
		got = m
		cancel()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.ID != "poison" || got.Headers["x-original-topic"] != "orders" {
		t.Fatalf("missing DLQ message: %+v", got)
	}
}

func TestKafkaSubscribeRetriesTransientError(t *testing.T) {
	c := cluster(t, 1, "retry-orders")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("retry-grp"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.Publish(ctx, spi.Message{Topic: "retry-orders", ID: "m1"}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	sub, stop := context.WithCancel(ctx)
	defer stop()
	err := b.Subscribe(sub, "retry-orders", func(_ context.Context, _ spi.Message) error {
		if attempts.Add(1) < 3 {
			return errors.New("transient error")
		}
		stop()
		return nil
	})
	if err != nil || attempts.Load() != 3 {
		t.Fatalf("attempts=%d err=%v", attempts.Load(), err)
	}
}

func TestKafkaOnStopDoesNotCloseProducerWhileHandlerActive(t *testing.T) {
	c := cluster(t, 1, "stop-orders")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("stop-grp"))
	if err := b.Publish(t.Context(), spi.Message{Topic: "stop-orders", ID: "m1"}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	subDone := make(chan error, 1)
	go func() {
		subDone <- b.Subscribe(t.Context(), "stop-orders", func(_ context.Context, _ spi.Message) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	shortCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := b.OnStop(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded while handler active, got %v", err)
	}
	if b.Client().Context().Err() != nil {
		t.Fatal("producer closed while active handler still running")
	}
	close(release)
	if err := <-subDone; err != nil {
		t.Fatal(err)
	}
	if err := b.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b.Client().Context().Err() == nil {
		t.Fatal("producer not closed after handler finished")
	}
}

func TestKafkaCheckFetchErrorsAllowsTransient(t *testing.T) {
	b, err := New(WithBrokers("localhost:9092"))
	if err != nil {
		t.Fatal(err)
	}
	transient := kgo.Fetches{{Topics: []kgo.FetchTopic{{Topic: "orders", Partitions: []kgo.FetchPartition{{Partition: 0, Err: errors.New("leader not available")}}}}}}
	if err := b.checkFetchErrors(t.Context(), transient); err != nil {
		t.Fatalf("transient fetch error aborted consumer: %v", err)
	}
	fatal := kgo.Fetches{{Topics: []kgo.FetchTopic{{Topic: "orders", Partitions: []kgo.FetchPartition{{Partition: 0, Err: kgo.ErrClientClosed}}}}}}
	if err := b.checkFetchErrors(t.Context(), fatal); !errors.Is(err, kgo.ErrClientClosed) {
		t.Fatalf("expected fatal ErrClientClosed, got %v", err)
	}
}
