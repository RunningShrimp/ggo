package order

import (
	"context"
	"errors"
	"log/slog"

	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/sqlrepo"
)

// RelayOption configures OutboxRelay construction (GGO008).
type RelayOption func(*OutboxRelay) error

func WithRelayRepo(r *sqlrepo.Repo) RelayOption {
	return func(o *OutboxRelay) error {
		if r == nil {
			return errors.New("order/relay: nil repo")
		}
		o.repo = r
		return nil
	}
}

func WithRelayPublisher(pub spi.Publisher) RelayOption {
	return func(o *OutboxRelay) error {
		if contract.IsNil(pub) {
			return errors.New("order/relay: nil publisher")
		}
		o.pub = pub
		return nil
	}
}

func WithRelayInterval(d time.Duration) RelayOption {
	return func(o *OutboxRelay) error {
		if d <= 0 {
			return errors.New("order/relay: interval must be positive")
		}
		o.interval = d
		return nil
	}
}

func WithRelayBatchSize(n int) RelayOption {
	return func(o *OutboxRelay) error {
		if n <= 0 {
			return errors.New("order/relay: batch size must be positive")
		}
		o.batchSize = n
		return nil
	}
}

func WithRelayLogger(l *slog.Logger) RelayOption {
	return func(o *OutboxRelay) error {
		if l == nil {
			return errors.New("order/relay: nil logger")
		}
		o.logger = l
		return nil
	}
}

// OutboxRelay polls order_outbox and publishes unpublished events via spi.Publisher.
type OutboxRelay struct {
	repo      *sqlrepo.Repo
	pub       spi.Publisher
	interval  time.Duration
	batchSize int
	logger    *slog.Logger
	worker    *host.WorkerTransport
}

var _ host.Transport = (*OutboxRelay)(nil)

func NewOutboxRelay(opts ...RelayOption) (*OutboxRelay, error) {
	r := &OutboxRelay{
		interval:  time.Second,
		batchSize: 32,
		logger:    slog.Default(),
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order/relay: nil option")
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	if r.repo == nil || r.pub == nil {
		return nil, errors.New("order/relay: repo and publisher are required")
	}
	worker, err := host.NewWorkerTransport(host.WithWorkerName("order-outbox-relay"), host.WithWorkerRun(r.run))
	if err != nil {
		return nil, err
	}
	r.worker = worker
	return r, nil
}

// Flush publishes one batch of pending outbox events and marks them published.
func (r *OutboxRelay) Flush(ctx context.Context) (int, error) {
	events, err := r.repo.ListPendingOutbox(ctx, r.batchSize)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, evt := range events {
		msg := spi.Message{
			Topic:          evt.Topic,
			Key:            evt.AggregateID,
			IdempotencyKey: evt.IdempotencyKey,
			Payload:        evt.Payload,
		}
		if err := r.pub.Publish(ctx, msg); err != nil {
			return sent, err
		}
		if err := r.repo.MarkOutboxPublished(ctx, evt.ID, time.Now().UTC()); err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}

func (r *OutboxRelay) run(ctx context.Context, stop <-chan struct{}) error {
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return nil
		case <-ctx.Done():
			return nil
		case <-t.C:
			if _, err := r.Flush(ctx); err != nil && !errors.Is(err, context.Canceled) {
				r.logger.ErrorContext(ctx, "outbox relay flush failed", "err", err)
			}
		}
	}
}

func (r *OutboxRelay) Name() string                                        { return r.worker.Name() }
func (r *OutboxRelay) Role() host.TransportRole                            { return r.worker.Role() }
func (r *OutboxRelay) Bind(ctx context.Context) (host.EndpointAddr, error) { return r.worker.Bind(ctx) }
func (r *OutboxRelay) Serve(ctx context.Context) error                     { return r.worker.Serve(ctx) }
func (r *OutboxRelay) Drain(ctx context.Context) error                     { return r.worker.Drain(ctx) }
