package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

const maxQuoteBodyBytes = 64 << 10

type quoteResp struct {
	SKU       string `json:"sku"`
	UnitCents int64  `json:"unit_cents"`
	Stock     int    `json:"stock"`
}

// Remote calls a pricing service over HTTP wrapped in kit/resilience.OutboundRoundTripper.
type Remote struct {
	baseURL        string
	client         *http.Client
	roundTripper   http.RoundTripper
	timeout        time.Duration
	attemptTimeout time.Duration
	breaker        *resilience.CircuitBreaker
}

var _ domain.PricingPort = (*Remote)(nil)

// RemoteOption configures a Remote pricing client.
type RemoteOption func(*Remote) error

func WithBaseURL(raw string) RemoteOption {
	return func(r *Remote) error {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("order/pricing: invalid base URL")
		}
		r.baseURL = strings.TrimRight(raw, "/")
		return nil
	}
}

func WithTransport(rt http.RoundTripper) RemoteOption {
	return func(r *Remote) error {
		if rt == nil {
			return errors.New("order/pricing: nil transport")
		}
		r.roundTripper = rt
		return nil
	}
}

func WithTimeout(d time.Duration) RemoteOption {
	return func(r *Remote) error {
		if d <= 0 {
			return errors.New("order/pricing: timeout must be positive")
		}
		r.timeout = d
		return nil
	}
}

func WithAttemptTimeout(d time.Duration) RemoteOption {
	return func(r *Remote) error {
		if d <= 0 {
			return errors.New("order/pricing: attempt timeout must be positive")
		}
		r.attemptTimeout = d
		return nil
	}
}

func WithBreaker(b *resilience.CircuitBreaker) RemoteOption {
	return func(r *Remote) error {
		r.breaker = b
		return nil
	}
}

// NewRemote constructs a remote pricing adapter backed by kit/resilience.OutboundRoundTripper.
func NewRemote(opts ...RemoteOption) (*Remote, error) {
	r := &Remote{
		timeout:        2 * time.Second,
		attemptTimeout: 800 * time.Millisecond,
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order/pricing: nil remote option")
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	if r.baseURL == "" {
		return nil, errors.New("order/pricing: base URL is required")
	}
	rtOpts := []resilience.OutboundOption{
		resilience.WithAttemptTimeout(r.attemptTimeout),
		resilience.WithMinRemainingBudget(20 * time.Millisecond),
		resilience.WithOutboundRetry(
			resilience.WithIdempotent(true),
			resilience.WithMaxAttempts(2),
			resilience.WithBaseDelay(5*time.Millisecond),
			resilience.WithMaxDelay(20*time.Millisecond),
		),
	}
	if r.breaker != nil {
		rtOpts = append(rtOpts, resilience.WithOutboundBreaker(r.breaker))
	}
	wrapped, err := resilience.OutboundRoundTripper(r.roundTripper, rtOpts...)
	if err != nil {
		return nil, fmt.Errorf("order/pricing: outbound roundtripper: %w", err)
	}
	r.client = &http.Client{Timeout: r.timeout, Transport: wrapped}
	return r, nil
}

// Quote fetches SKU pricing and stock from the remote pricing service.
func (r *Remote) Quote(ctx context.Context, tenant, sku string, qty int) (domain.Quote, error) {
	endpoint := r.baseURL + "/v1/pricing/" + url.PathEscape(sku) + "?qty=" + strconv.Itoa(qty)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return domain.Quote{}, fmt.Errorf("order/pricing: build request: %w", err)
	}
	if tenant != "" {
		req.Header.Set("X-Tenant", tenant)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return domain.Quote{}, fmt.Errorf("order/pricing: remote quote: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxQuoteBodyBytes))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode == http.StatusNotFound {
		return domain.Quote{}, domain.ErrUnknownSKU
	}
	if resp.StatusCode != http.StatusOK {
		return domain.Quote{}, fmt.Errorf("order/pricing: remote status %d", resp.StatusCode)
	}
	var out quoteResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxQuoteBodyBytes)).Decode(&out); err != nil {
		return domain.Quote{}, fmt.Errorf("order/pricing: decode quote: %w", err)
	}
	return domain.Quote{SKU: out.SKU, UnitCents: out.UnitCents, Stock: out.Stock}, nil
}
