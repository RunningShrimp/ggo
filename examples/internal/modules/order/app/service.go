// Package app orchestrates order use cases using only domain/, spi.TxManager, and context.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
)

const defaultOrderTTL = 15 * time.Minute

// Actor represents the authenticated caller passed from transport adapters.
type Actor struct {
	Subject string
	Tenant  string
	IsAdmin bool
}

// CreateCommand carries validated input for creating an order.
type CreateCommand struct {
	Actor          Actor
	SKU            string
	Quantity       int
	IdempotencyKey string
	TTL            time.Duration
}

// ActionCommand identifies a single order targeted by get/pay/cancel.
type ActionCommand struct {
	Actor   Actor
	OrderID string
}

// Option configures Service construction (GGO008).
type Option func(*Service) error

func WithRepo(r domain.OrderRepo) Option {
	return func(s *Service) error {
		if r == nil {
			return errors.New("order/app: repo must not be nil")
		}
		s.repo = r
		return nil
	}
}

func WithPricing(p domain.PricingPort) Option {
	return func(s *Service) error {
		if p == nil {
			return errors.New("order/app: pricing must not be nil")
		}
		s.pricing = p
		return nil
	}
}

func WithOutbox(w domain.OutboxWriter) Option {
	return func(s *Service) error {
		if w == nil {
			return errors.New("order/app: outbox must not be nil")
		}
		s.outbox = w
		return nil
	}
}

func WithTxManager(tx spi.TxManager) Option {
	return func(s *Service) error {
		if tx == nil {
			return errors.New("order/app: tx manager must not be nil")
		}
		s.tx = tx
		return nil
	}
}

func WithClock(fn func() time.Time) Option {
	return func(s *Service) error {
		if fn == nil {
			return errors.New("order/app: clock must not be nil")
		}
		s.now = fn
		return nil
	}
}

func WithIDGen(fn func() string) Option {
	return func(s *Service) error {
		if fn == nil {
			return errors.New("order/app: idgen must not be nil")
		}
		s.nextID = fn
		return nil
	}
}

// Service implements order use cases with zero transport or SDK dependencies.
type Service struct {
	repo    domain.OrderRepo
	pricing domain.PricingPort
	outbox  domain.OutboxWriter
	tx      spi.TxManager
	now     func() time.Time
	nextID  func() string
}

func randomOrderID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return "ord-" + hex.EncodeToString(buf[:])
}

// NewService validates dependencies and constructs an order application Service.
func NewService(opts ...Option) (*Service, error) {
	s := &Service{
		now:    func() time.Time { return time.Now().UTC() },
		nextID: randomOrderID,
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order/app: nil option")
		}
		if err := opt(s); err != nil {
			return nil, err
		}
	}
	if s.repo == nil || s.pricing == nil || s.outbox == nil || s.tx == nil {
		return nil, errors.New("order/app: repo, pricing, outbox, and tx manager are required")
	}
	return s, nil
}

// Create validates idempotency, quotes pricing, checks stock and overflow, and writes order + outbox atomically.
func (s *Service) Create(ctx context.Context, cmd CreateCommand) (*domain.Order, error) {
	if cmd.Actor.Tenant == "" || cmd.Actor.Subject == "" ||
		strings.TrimSpace(cmd.SKU) == "" || len(cmd.SKU) > domain.MaxSKULength || cmd.Quantity <= 0 {
		return nil, domain.ErrInvalidInput
	}
	if cmd.IdempotencyKey != "" {
		existing, err := s.findExisting(ctx, cmd.Actor, cmd.IdempotencyKey, cmd.SKU, cmd.Quantity)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return existing, nil
		}
	}

	quote, err := s.pricing.Quote(ctx, cmd.Actor.Tenant, cmd.SKU, cmd.Quantity)
	if err != nil {
		return nil, fmt.Errorf("order/app: quote %s: %w", cmd.SKU, err)
	}
	if quote.Stock < cmd.Quantity {
		return nil, domain.ErrOutOfStock
	}

	now := s.now()
	ttl := cmd.TTL
	if ttl <= 0 {
		ttl = defaultOrderTTL
	}
	o, err := domain.NewOrder(
		domain.WithID(s.nextID()),
		domain.WithTenant(cmd.Actor.Tenant),
		domain.WithOwnerID(cmd.Actor.Subject),
		domain.WithSKU(cmd.SKU),
		domain.WithQuantity(cmd.Quantity),
		domain.WithUnitCents(quote.UnitCents),
		domain.WithIdempotencyKey(cmd.IdempotencyKey),
		domain.WithTimestamps(now, now.Add(ttl)),
	)
	if err != nil {
		return nil, err
	}

	err = s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		if err := s.repo.Create(txCtx, o); err != nil {
			return err
		}
		return s.emit(txCtx, "order.created", o, now)
	})
	if errors.Is(err, domain.ErrIdempotencyConflict) && cmd.IdempotencyKey != "" {
		existing, lookupErr := s.findExisting(ctx, cmd.Actor, cmd.IdempotencyKey, cmd.SKU, cmd.Quantity)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if existing != nil {
			return existing, nil
		}
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("order/app: create order: %w", err)
	}
	return o, nil
}

// Get loads an order scoped to actor's tenant and ownership.
func (s *Service) Get(ctx context.Context, cmd ActionCommand) (*domain.Order, error) {
	return s.loadOwned(ctx, cmd)
}

// Pay transitions a pending, non-expired order to paid and records order.paid in outbox.
func (s *Service) Pay(ctx context.Context, cmd ActionCommand) (*domain.Order, error) {
	o, err := s.loadOwned(ctx, cmd)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := o.Pay(now); err != nil {
		if errors.Is(err, domain.ErrExpired) {
			if txErr := s.markExpired(ctx, o); txErr != nil {
				return nil, txErr
			}
		}
		return nil, err
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		ok, uerr := s.repo.TransitionStatus(txCtx, o.Tenant, o.ID, domain.StatusPending, domain.StatusPaid)
		if uerr != nil {
			return uerr
		}
		if !ok {
			return domain.ErrInvalidState
		}
		return s.emit(txCtx, "order.paid", o, now)
	}); err != nil {
		return nil, fmt.Errorf("order/app: pay order: %w", err)
	}
	return o, nil
}

// Cancel transitions a pending order to cancelled and records order.cancelled in outbox.
func (s *Service) Cancel(ctx context.Context, cmd ActionCommand) (*domain.Order, error) {
	o, err := s.loadOwned(ctx, cmd)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := o.Cancel(now); err != nil {
		if errors.Is(err, domain.ErrExpired) {
			if txErr := s.markExpired(ctx, o); txErr != nil {
				return nil, txErr
			}
		}
		return nil, err
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		ok, uerr := s.repo.TransitionStatus(txCtx, o.Tenant, o.ID, domain.StatusPending, domain.StatusCancelled)
		if uerr != nil {
			return uerr
		}
		if !ok {
			return domain.ErrInvalidState
		}
		return s.emit(txCtx, "order.cancelled", o, now)
	}); err != nil {
		return nil, fmt.Errorf("order/app: cancel order: %w", err)
	}
	return o, nil
}

func (s *Service) markExpired(ctx context.Context, o *domain.Order) error {
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		_, uerr := s.repo.TransitionStatus(txCtx, o.Tenant, o.ID, domain.StatusPending, domain.StatusExpired)
		return uerr
	}); err != nil {
		return fmt.Errorf("order/app: expire order: %w", err)
	}
	return nil
}

func (s *Service) findExisting(ctx context.Context, actor Actor, key, sku string, qty int) (*domain.Order, error) {
	o, err := s.repo.FindByIdempotencyKey(ctx, actor.Tenant, key)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("order/app: lookup idempotency key: %w", err)
	}
	if o.OwnerID != actor.Subject || o.SKU != sku || o.Quantity != qty {
		return nil, domain.ErrIdempotencyConflict
	}
	return o, nil
}

func (s *Service) loadOwned(ctx context.Context, cmd ActionCommand) (*domain.Order, error) {
	if cmd.Actor.Tenant == "" || cmd.Actor.Subject == "" || cmd.OrderID == "" {
		return nil, domain.ErrInvalidInput
	}
	o, err := s.repo.FindByID(ctx, cmd.Actor.Tenant, cmd.OrderID)
	if err != nil {
		return nil, err
	}
	if o.OwnerID != cmd.Actor.Subject && !cmd.Actor.IsAdmin {
		return nil, domain.ErrForbidden
	}
	return o, nil
}

func (s *Service) emit(ctx context.Context, topic string, o *domain.Order, now time.Time) error {
	payload, err := json.Marshal(struct {
		OrderID     string `json:"order_id"`
		Tenant      string `json:"tenant"`
		SKU         string `json:"sku"`
		Quantity    int    `json:"quantity"`
		AmountCents int64  `json:"amount_cents"`
		Status      string `json:"status"`
	}{o.ID, o.Tenant, o.SKU, o.Quantity, o.AmountCents, string(o.Status)})
	if err != nil {
		return fmt.Errorf("order/app: marshal outbox: %w", err)
	}
	evtID := fmt.Sprintf("evt-%s-%s", o.ID, topic)
	idemKey := evtID
	if o.IdempotencyKey != "" {
		idemKey = o.IdempotencyKey + ":" + topic
	}
	return s.outbox.Write(ctx, domain.OutboxEvent{
		ID:             evtID,
		AggregateID:    o.ID,
		Tenant:         o.Tenant,
		Topic:          topic,
		IdempotencyKey: idemKey,
		Payload:        payload,
		CreatedAt:      now,
	})
}
