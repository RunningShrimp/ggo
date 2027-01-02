// Package order provides thin wiring combining domain, app, sqlrepo, pricing, and httpx.
package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	httpxadapter "github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/sqlrepo"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/app"
	ordercontract "github.com/RunningShrimp/ggo/examples/internal/modules/order/contract"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
	"github.com/RunningShrimp/ggo/kit/data"
)

// Option configures Module construction (GGO008).
type Option func(*cfg) error

type cfg struct {
	db             *sql.DB
	pricing        domain.PricingPort
	clock          func() time.Time
	traceInjector  func(context.Context, map[string]string)
	outboxDisabled bool
}

type noopOutbox struct{}

func (noopOutbox) Write(context.Context, domain.OutboxEvent) error { return nil }

// WithOutboxDisabled substitutes a no-op OutboxWriter when no outbox relay is wired (e.g. monolith).
func WithOutboxDisabled() Option {
	return func(c *cfg) error {
		c.outboxDisabled = true
		return nil
	}
}

func WithDB(db *sql.DB) Option {
	return func(c *cfg) error {
		if db == nil {
			return errors.New("order: nil db")
		}
		c.db = db
		return nil
	}
}

func WithPricing(p domain.PricingPort) Option {
	return func(c *cfg) error {
		if p == nil {
			return errors.New("order: nil pricing port")
		}
		c.pricing = p
		return nil
	}
}

func WithClock(fn func() time.Time) Option {
	return func(c *cfg) error {
		if fn == nil {
			return errors.New("order: nil clock")
		}
		c.clock = fn
		return nil
	}
}

// WithTraceInjector forwards an optional trace header injector to sqlrepo for outbox records.
func WithTraceInjector(fn func(context.Context, map[string]string)) Option {
	return func(c *cfg) error {
		if fn == nil {
			return errors.New("order: nil trace injector")
		}
		c.traceInjector = fn
		return nil
	}
}

// Module bundles the wired order use-case service, repository, and HTTP adapter.
type Module struct {
	Service *app.Service
	Repo    *sqlrepo.Repo
	HTTP    *httpxadapter.Handler
}

var _ ordercontract.OrderReader = (*Module)(nil)

// NewModule initializes the order schema and wires repository, TxManager, service, and HTTP adapter.
func NewModule(ctx context.Context, opts ...Option) (*Module, error) {
	var c cfg
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if c.db == nil || c.pricing == nil {
		return nil, errors.New("order: db and pricing port are required")
	}
	if err := sqlrepo.InitSchema(ctx, c.db); err != nil {
		return nil, err
	}
	repoOpts := []sqlrepo.Option{sqlrepo.WithDB(c.db)}
	if c.traceInjector != nil {
		repoOpts = append(repoOpts, sqlrepo.WithTraceInjector(c.traceInjector))
	}
	repo, err := sqlrepo.New(repoOpts...)
	if err != nil {
		return nil, err
	}
	txMgr, err := data.NewTxManager(data.WithDB(c.db))
	if err != nil {
		return nil, fmt.Errorf("order: tx manager: %w", err)
	}
	var outboxWriter domain.OutboxWriter = repo
	if c.outboxDisabled {
		outboxWriter = noopOutbox{}
	}
	appOpts := []app.Option{
		app.WithRepo(repo),
		app.WithPricing(c.pricing),
		app.WithOutbox(outboxWriter),
		app.WithTxManager(txMgr),
	}
	if c.clock != nil {
		appOpts = append(appOpts, app.WithClock(c.clock))
	}
	svc, err := app.NewService(appOpts...)
	if err != nil {
		return nil, err
	}
	return &Module{Service: svc, Repo: repo, HTTP: httpxadapter.New(svc)}, nil
}

// Routes mounts HTTP endpoints on s.
func (m *Module) Routes(s *httpx.Server) { m.HTTP.Routes(s) }

// ErrorMapper exposes the module's contract error mapper.
func ErrorMapper(err error) *contract.Error { return httpxadapter.ErrorMapper(err) }

// GetSummary implements ordercontract.OrderReader for cross-module reads.
func (m *Module) GetSummary(ctx context.Context, tenant, id string) (ordercontract.OrderSummary, error) {
	o, err := m.Repo.FindByID(ctx, tenant, id)
	if err != nil {
		return ordercontract.OrderSummary{}, err
	}
	return ordercontract.OrderSummary{
		ID:          o.ID,
		Tenant:      o.Tenant,
		OwnerID:     o.OwnerID,
		SKU:         o.SKU,
		Quantity:    o.Quantity,
		UnitCents:   o.UnitCents,
		AmountCents: o.AmountCents,
		Status:      string(o.Status),
		ExpiresAt:   o.ExpiresAt,
		CreatedAt:   o.CreatedAt,
	}, nil
}
