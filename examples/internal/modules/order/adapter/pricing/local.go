// Package pricing provides both in-process (monolith) and remote HTTP (microservice)
// implementations of domain.PricingPort.
package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"sync"

	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
)

// Item describes a SKU price in cents and available stock.
type Item struct {
	UnitCents int64 `json:"unit_cents"`
	Stock     int   `json:"stock"`
}

// Local is the in-process monolith implementation of domain.PricingPort.
type Local struct {
	mu      sync.RWMutex
	catalog map[string]Item
}

var _ domain.PricingPort = (*Local)(nil)

// LocalOption configures a Local pricing catalog.
type LocalOption func(*Local) error

// WithCatalog seeds SKU pricing and stock entries.
func WithCatalog(entries map[string]Item) LocalOption {
	return func(l *Local) error {
		l.catalog = maps.Clone(entries)
		return nil
	}
}

// DefaultCatalog returns the sample SKU catalog used by monolith/order-svc demos.
func DefaultCatalog() map[string]Item {
	return map[string]Item{
		"sku-book":   {UnitCents: 120000, Stock: 50},
		"sku-pen":    {UnitCents: 15000, Stock: 100},
		"sku-laptop": {UnitCents: 8980000, Stock: 5},
		"sku-empty":  {UnitCents: 5000, Stock: 0},
	}
}

// NewLocal constructs an in-process pricing adapter.
func NewLocal(opts ...LocalOption) (*Local, error) {
	l := &Local{catalog: DefaultCatalog()}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order/pricing: nil local option")
		}
		if err := opt(l); err != nil {
			return nil, err
		}
	}
	if l.catalog == nil {
		l.catalog = map[string]Item{}
	}
	return l, nil
}

// Quote resolves unit price and stock while respecting ctx cancellation.
func (l *Local) Quote(ctx context.Context, _ string, sku string, _ int) (domain.Quote, error) {
	if err := ctx.Err(); err != nil {
		return domain.Quote{}, err
	}
	l.mu.RLock()
	item, ok := l.catalog[sku]
	l.mu.RUnlock()
	if !ok {
		return domain.Quote{}, domain.ErrUnknownSKU
	}
	return domain.Quote{SKU: sku, UnitCents: item.UnitCents, Stock: item.Stock}, nil
}

// PricingHTTPHandler exposes Local over HTTP GET /v1/pricing/{sku}?qty=N for remote assembly tests and demos.
func PricingHTTPHandler(local *Local) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/pricing/{sku}", func(w http.ResponseWriter, r *http.Request) {
		sku := r.PathValue("sku")
		qty, _ := strconv.Atoi(r.URL.Query().Get("qty"))
		q, err := local.Quote(r.Context(), r.Header.Get("X-Tenant"), sku, qty)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if errors.Is(err, domain.ErrUnknownSKU) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown sku"})
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(quoteResp{SKU: q.SKU, UnitCents: q.UnitCents, Stock: q.Stock})
	})
	return mux
}
