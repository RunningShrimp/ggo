package kafkabroker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/twmb/franz-go/pkg/kerr"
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
	opts := []Option{
		WithBrokers(c.ListenAddrs()...),
		WithConsumerGroup("orders"),
		WithClientOptions(kgo.FetchMaxWait(50 * time.Millisecond)),
	}
	b := newBroker(t, opts...)
	spitest.TestBroker(t, func(*testing.T) (spi.Publisher, spi.Subscriber) { return b, b })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		return newBroker(t, opts...).AsWorkerTransport()
	})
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
	var unsettledSeen atomic.Int32
	sub1, stop1 := context.WithCancel(ctx)
	defer stop1()
	err := b.SubscribeDelivery(sub1, topic, func(ctx context.Context, d spi.Delivery) error {
		m := d.Message()
		if m.Key != "same" || string(m.Payload) != m.ID {
			t.Errorf("bad message %+v", m)
		}
		got = append(got, m.ID)
		switch {
		case m.ID == "2" && len(got) == 2:
			return d.Nack(ctx, true)
		case m.ID == "3":
			if unsettledSeen.Add(1) == 2 {
				stop1()
			}
			return nil // no settlement: must rewind/retry and never commit this offset
		default:
			return d.Ack(ctx)
		}
	}, spi.WithConcurrency(4), spi.WithPrefetch(16))
	if err != nil || ctx.Err() != nil || !slices.Equal(got, []string{"1", "2", "2", "3", "3"}) {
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
	defer cl.Close()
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
	if cl.Context().Err() != nil {
		t.Fatal("OnStop closed a caller-borrowed producer")
	}
	if err = b.Publish(t.Context(), spi.Message{Topic: "orders"}); err == nil {
		t.Fatal("post-stop publish accepted")
	}
	owned := newBroker(t, WithBrokers(c.ListenAddrs()...))
	ownedCl := owned.Client()
	if err = owned.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ownedCl.Context().Err() == nil {
		t.Fatal("owned producer still running after OnStop")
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
	var wg sync.WaitGroup
	for _, topic := range []string{"orders", "events"} {
		if err := b.Publish(ctx, spi.Message{Topic: topic}); err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("subscribe panic: %v", r)
				}
			}()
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
		})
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
	wg.Wait()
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
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		subDone <- b.Subscribe(t.Context(), "stop-orders", func(_ context.Context, _ spi.Message) error {
			close(started)
			<-release
			return nil
		})
	})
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
	wg.Wait()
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

func TestKafkaCheckFetchErrorsClassifiesAuthAndACL(t *testing.T) {
	b, err := New(WithBrokers("localhost:9092"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []*kerr.Error{
		kerr.TopicAuthorizationFailed,
		kerr.GroupAuthorizationFailed,
		kerr.ClusterAuthorizationFailed,
		kerr.TransactionalIDAuthorizationFailed,
		kerr.DelegationTokenAuthorizationFailed,
		kerr.SaslAuthenticationFailed,
		kerr.UnsupportedSaslMechanism,
		kerr.IllegalSaslState,
		kerr.InvalidTopicException,
		kerr.SecurityDisabled,
	} {
		fs := kgo.Fetches{{Topics: []kgo.FetchTopic{{Topic: "orders", Partitions: []kgo.FetchPartition{{Partition: 0, Err: sentinel}}}}}}
		if err := b.checkFetchErrors(t.Context(), fs); !errors.Is(err, sentinel) {
			t.Fatalf("expected fatal error %v, got %v", sentinel, err)
		}
	}
}

func TestKafkaNoDLQOrCommitOnShutdownCancel(t *testing.T) {
	c := cluster(t, 1, "cancel-orders", "cancel-dead")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("cancel-grp"), WithDLQTopic("cancel-dead"))
	if err := b.Publish(t.Context(), spi.Message{Topic: "cancel-orders", ID: "m1", Payload: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	subDone := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		subDone <- b.SubscribeDelivery(t.Context(), "cancel-orders", func(_ context.Context, _ spi.Delivery) error {
			close(entered)
			<-release
			return errors.New("interrupted by shutdown")
		})
	})
	<-entered
	b.signal()
	close(release)
	if err := <-subDone; err != nil {
		t.Fatalf("unexpected subscribe error on shutdown: %v", err)
	}
	wg.Wait()
	if info := c.GroupInfo("cancel-grp"); info != nil && info.Commits["cancel-orders"][0].Offset > 0 {
		t.Fatalf("committed offset on shutdown cancellation: %+v", info.Commits)
	}
	// Verify nothing was sent to the DLQ topic.
	checkCtx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.ConsumeTopics("cancel-dead"))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if fs := cl.PollRecords(checkCtx, 10); fs.NumRecords() != 0 {
		t.Fatalf("message wrongly dead-lettered on shutdown cancel: %d records", fs.NumRecords())
	}
}

func TestKafkaFailureWithoutDLQRewindsAndContinuesOtherPartitions(t *testing.T) {
	c := cluster(t, 2, "iso")
	b := newBroker(t,
		WithBrokers(c.ListenAddrs()...),
		WithConsumerGroup("iso-grp"),
		WithClientOptions(kgo.RecordPartitioner(kgo.ManualPartitioner()), kgo.FetchMaxWait(30*time.Millisecond)),
	)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	records := []*kgo.Record{
		{Topic: "iso", Partition: 0, Value: []byte("bad")},
		{Topic: "iso", Partition: 1, Value: []byte("good")},
	}
	if err := b.Client().ProduceSync(ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
	var p0Attempts, p1Done atomic.Int32
	sub, stop := context.WithCancel(ctx)
	defer stop()
	err := b.SubscribeDelivery(sub, "iso", func(ctx context.Context, d spi.Delivery) error {
		if string(d.Message().Payload) == "bad" {
			if p0Attempts.Add(1) <= 3 {
				return errors.New("transient p0 failure")
			}
			if err := d.Ack(ctx); err != nil {
				return err
			}
			if p1Done.Load() == 1 {
				stop()
			}
			return nil
		}
		p1Done.Store(1)
		if err := d.Ack(ctx); err != nil {
			return err
		}
		if p0Attempts.Load() > 3 {
			stop()
		}
		return nil
	}, spi.WithConcurrency(2))
	if err != nil {
		t.Fatalf("consumer loop aborted instead of rewinding failing partition: %v", err)
	}
	if p1Done.Load() != 1 || p0Attempts.Load() < 4 {
		t.Fatalf("p1Done=%d p0Attempts=%d", p1Done.Load(), p0Attempts.Load())
	}
}

func TestKafkaNackFalseSkipsRetriesAndGoesToDLQ(t *testing.T) {
	c := cluster(t, 1, "rej", "rej-dlq")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("rej-grp"), WithDLQTopic("rej-dlq"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.Publish(ctx, spi.Message{Topic: "rej", ID: "p1"}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	sub, stop := context.WithCancel(ctx)
	defer stop()
	err := b.SubscribeDelivery(sub, "rej", func(ctx context.Context, d spi.Delivery) error {
		attempts.Add(1)
		defer stop()
		return d.Nack(ctx, false)
	})
	if err != nil || attempts.Load() != 1 {
		t.Fatalf("expected 1 attempt on Nack(false), got %d err=%v", attempts.Load(), err)
	}
}

func TestKafkaConsumerDoesNotInheritProducerOnlyOpts(t *testing.T) {
	producerOpts := []kgo.Opt{
		kgo.SeedBrokers("localhost:9092"),
		kgo.TransactionalID("tx-1"),
		kgo.DefaultProduceTopic("prod"),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ConsumeTopics("unrelated-topic"),
		kgo.ConsumerGroup("unrelated-group"),
	}
	extraOpts := []kgo.Opt{
		kgo.RecordPartitioner(kgo.ManualPartitioner()),
		kgo.FetchMaxWait(50 * time.Millisecond),
	}
	opts := consumerClientOpts(producerOpts, extraOpts, "grp", "orders")
	for _, opt := range opts {
		if _, isProducer := opt.(kgo.ProducerOpt); isProducer {
			t.Fatalf("producer-only option leaked into consumer options: %T", opt)
		}
	}
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if topics := cl.GetConsumeTopics(); !slices.Equal(topics, []string{"orders"}) {
		t.Fatalf("borrowed producer consumer opts leaked topics: %v", topics)
	}
}

func TestKafkaProcessSeparatesSamePartitionAcrossTopics(t *testing.T) {
	c := cluster(t, 1, "topic-a", "topic-b")
	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithConsumerGroup("multi-grp"))
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.ConsumeTopics("topic-a", "topic-b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	fs := kgo.Fetches{{Topics: []kgo.FetchTopic{
		{Topic: "topic-a", Partitions: []kgo.FetchPartition{{Partition: 0, Records: []*kgo.Record{{Topic: "topic-a", Partition: 0, Offset: 10, Value: []byte("a")}}}}},
		{Topic: "topic-b", Partitions: []kgo.FetchPartition{{Partition: 0, Records: []*kgo.Record{{Topic: "topic-b", Partition: 0, Offset: 20, Value: []byte("b")}}}}},
	}}}
	rewind, _, err := b.process(t.Context(), cl, fs, func(ctx context.Context, d spi.Delivery) error {
		if d.Message().Topic == "topic-a" {
			return d.Nack(ctx, true)
		}
		return d.Nack(ctx, true)
	}, 2)
	if err != nil {
		t.Fatalf("process error: %v", err)
	}
	if rewind["topic-a"][0].Offset != 10 || rewind["topic-b"][0].Offset != 20 {
		t.Fatalf("partition 0 collided across topics: %+v", rewind)
	}
}

func TestKafkaDLQPreservesTypeAndLogsSkipWithoutDLQ(t *testing.T) {
	c := cluster(t, 1, "src-orders", "dead-orders")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	noDLQ := newBroker(t, WithBrokers(c.ListenAddrs()...), WithLogger(logger))
	adv, retryLater, err := noDLQ.deadLetterOrSkip(t.Context(), &kgo.Record{Topic: "src-orders", Partition: 0, Offset: 7}, nil)
	if !adv || retryLater || err != nil || !bytes.Contains(logs.Bytes(), []byte("skipped without DLQ")) {
		t.Fatalf("expected warning log on Nack(false) without DLQ: adv=%v retry=%v err=%v logs=%s",
			adv, retryLater, err, logs.String())
	}

	b := newBroker(t, WithBrokers(c.ListenAddrs()...), WithDLQTopic("dead-orders"))
	recNoType := &kgo.Record{Topic: "src-orders", Partition: 0, Offset: 1, Value: []byte("v1")}
	recWithType := &kgo.Record{
		Topic: "src-orders", Partition: 0, Offset: 2, Value: []byte("v2"),
		Headers: []kgo.RecordHeader{{Key: "ce-type", Value: []byte("order.created")}},
	}
	for _, r := range []*kgo.Record{recNoType, recWithType} {
		adv, retryLater, err := b.deadLetterOrSkip(t.Context(), r, nil)
		if !adv || retryLater || err != nil {
			t.Fatalf("deadLetterOrSkip failed: adv=%v retry=%v err=%v", adv, retryLater, err)
		}
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.ConsumeTopics("dead-orders"))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var types []string
	for len(types) < 2 && ctx.Err() == nil {
		cl.PollFetches(ctx).EachRecord(func(r *kgo.Record) {
			types = append(types, decode(r).Type)
		})
	}
	if !slices.Equal(types, []string{"src-orders", "order.created"}) {
		t.Fatalf("DLQ ce-type mismatch: got %v, want [src-orders order.created]", types)
	}
}

func TestKafkaInvokerMiddlewareClearsPrincipalStripsSensitiveAndCloudEvents(t *testing.T) {
	if _, err := New(WithBrokers("localhost:9092"), WithInvokerMiddleware(nil)); err == nil {
		t.Fatal("nil invoker middleware accepted")
	}
	c := cluster(t, 1, "mw-orders")
	var gotMeta *spi.CallMeta
	var sawPrincipal bool
	var gotMsg spi.Message
	b := newBroker(t,
		WithBrokers(c.ListenAddrs()...),
		WithConsumerGroup("mw-grp"),
		WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, v any) (any, error) {
				gotMeta = m
				_, sawPrincipal = contract.PrincipalFromContext(ctx)
				return next(ctx, m, v)
			}
		}),
	)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.Publish(ctx, spi.Message{
		Topic:          "mw-orders",
		IdempotencyKey: "idem-9",
		ContentType:    "application/json",
		TraceParent:    "tp-9",
		Headers: map[string]string{
			"Authorization":       "Bearer secret",
			"Cookie":              "sid=secret",
			"Proxy-Authorization": "Basic secret",
			"X-Api-Key":           "k-secret",
			"Baggage":             "tenant=secret",
			":authority":          "spoof",
			"X-Safe":              "ok",
		},
	}); err != nil {
		t.Fatal(err)
	}
	spoofed, stop := context.WithCancel(contract.ContextWithPrincipal(ctx, contract.Principal{Subject: "spoofed"}))
	defer stop()
	err := b.Subscribe(spoofed, "mw-orders", func(_ context.Context, m spi.Message) error {
		gotMsg = m
		stop()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if sawPrincipal || gotMeta == nil || gotMeta.HasPrincipal {
		t.Fatalf("ambient principal leaked: saw=%v meta=%+v", sawPrincipal, gotMeta)
	}
	if gotMeta.Transport != "mq" || gotMeta.Operation != "mw-orders" || gotMeta.IdempotencyKey != "idem-9" || gotMeta.TraceParent != "tp-9" {
		t.Fatalf("unexpected CallMeta: %+v", gotMeta)
	}
	for _, k := range []string{"authorization", "cookie", "proxy-authorization", "x-api-key", "baggage", ":authority"} {
		if _, exists := gotMeta.Metadata[k]; exists {
			t.Fatalf("CallMeta.Metadata leaked %q", k)
		}
	}
	if gotMeta.Metadata["x-safe"] != "ok" {
		t.Fatalf("missing x-safe: %+v", gotMeta.Metadata)
	}
	if gotMsg.IdempotencyKey != "idem-9" || gotMsg.ContentType != "application/json" ||
		gotMsg.Headers["ce-idempotencykey"] != "idem-9" || gotMsg.Headers["content-type"] != "application/json" {
		t.Fatalf("CloudEvents headers mismatch: %+v", gotMsg)
	}
}
