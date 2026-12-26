// Package order provides thin wiring combining domain, app, sqlrepo, pricing, httpx, and grpcx.
package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	grpctransport "github.com/RunningShrimp/ggo/contrib/transport/grpc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/grpcx"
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
	db      *sql.DB
	pricing domain.PricingPort
	clock   func() time.Time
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
	repo, err := sqlrepo.New(sqlrepo.WithDB(c.db))
	if err != nil {
		return nil, err
	}
	txMgr, err := data.NewTxManager(data.WithDB(c.db))
	if err != nil {
		return nil, fmt.Errorf("order: tx manager: %w", err)
	}
	appOpts := []app.Option{
		app.WithRepo(repo),
		app.WithPricing(c.pricing),
		app.WithOutbox(repo),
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

// NewGRPCTransport mounts the exact same app.Service on contrib/transport/grpc.
func (m *Module) NewGRPCTransport(addr string, verifier contract.AuthVerifier) (*grpctransport.Transport, error) {
	opts := []grpcx.Option{grpcx.WithService(m.Service), grpcx.WithAddr(addr)}
	if verifier != nil {
		opts = append(opts, grpcx.WithAuthVerifier(verifier))
	}
	return grpcx.NewTransport(opts...)
}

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
