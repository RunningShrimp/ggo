package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

var ErrCircuitOpen = errors.New("client: circuit open")
var errTransient = errors.New("client: upstream failure")

type Breaker interface {
	Execute(context.Context, func(context.Context) error) error
}
type outboundCfg struct {
	sel                         *Selector
	rt                          http.RoundTripper
	factory                     func(string) Breaker
	ratio                       float64
	minRetries, attempts        int
	timeout, minBudget, maxWait time.Duration
	methods                     []string
	prop                        Propagator
}
type OutboundOption func(*outboundCfg) error

func WithSelector(s *Selector) OutboundOption {
	return contract.CheckedOption(s != nil, "client: invalid option", func(c *outboundCfg) { c.sel = s })
}
func WithBaseTransport(rt http.RoundTripper) OutboundOption {
	return contract.CheckedOption(!contract.IsNil(rt), "client: invalid option", func(c *outboundCfg) { c.rt = rt })
}
func WithBreakerFactory(f func(string) Breaker) OutboundOption {
	return contract.CheckedOption(f != nil, "client: invalid option", func(c *outboundCfg) { c.factory = f })
}
func WithRetryBudget(r float64, n int) OutboundOption {
	return contract.CheckedOption(r >= 0 && r <= 1 && n >= 0, "client: invalid option", func(c *outboundCfg) { c.ratio, c.minRetries = r, n })
}
func WithMaxAttempts(n int) OutboundOption {
	return contract.CheckedOption(n > 0, "client: invalid option", func(c *outboundCfg) { c.attempts = n })
}
func WithAttemptTimeout(d time.Duration) OutboundOption {
	return contract.CheckedOption(d > 0, "client: invalid option", func(c *outboundCfg) { c.timeout = d })
}
func WithMinRemainingBudget(d time.Duration) OutboundOption {
	return contract.CheckedOption(d >= 0, "client: invalid option", func(c *outboundCfg) { c.minBudget = d })
}
func WithMaxRetryAfter(d time.Duration) OutboundOption {
	return contract.CheckedOption(d >= 0, "client: invalid option", func(c *outboundCfg) { c.maxWait = d })
}
func WithIdempotentMethods(m ...string) OutboundOption {
	return contract.CheckedOption(true, "client: invalid option", func(c *outboundCfg) { c.methods = slices.Clone(m) })
}
func WithPropagator(p Propagator) OutboundOption {
	return contract.CheckedOption(!contract.IsNil(p), "client: invalid option", func(c *outboundCfg) { c.prop = p })
}

type OutboundClient struct {
	outboundCfg
	services sync.Map
}

func NewOutboundClient(opts ...OutboundOption) (*OutboundClient, error) {
	c := &OutboundClient{outboundCfg: outboundCfg{rt: http.DefaultTransport, attempts: 1, minBudget: 5 * time.Millisecond, maxWait: 5 * time.Second, ratio: .2, minRetries: 10, methods: strings.Fields("GET HEAD OPTIONS PUT DELETE"), prop: W3CTraceBaggagePropagator{}}}
	if e := contract.ApplyOptions(&c.outboundCfg, opts, "client: nil option"); e != nil {
		return nil, e
	}
	return c, nil
}
func (c *OutboundClient) HTTPClient() *http.Client {
	return &http.Client{Transport: c, Timeout: 30 * time.Second}
}
func (c *OutboundClient) Close() error {
	if rt, ok := c.rt.(interface{ CloseIdleConnections() }); ok {
		rt.CloseIdleConnections()
	}
	return nil
}

type service struct {
	once              sync.Once
	breaker           Breaker
	mu                sync.Mutex
	requests, retries []time.Time
	failures          int
	openUntil         time.Time
	probing           bool
}

func (s *service) Execute(ctx context.Context, f func(context.Context) error) error {
	s.mu.Lock()
	if s.probing || time.Now().Before(s.openUntil) {
		s.mu.Unlock()
		return ErrCircuitOpen
	}
	s.probing = !s.openUntil.IsZero()
	s.mu.Unlock()
	err := f(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.probing = false
	if err == nil {
		s.failures = 0
		s.openUntil = time.Time{}
	} else if s.failures++; s.failures >= 5 {
		s.openUntil = time.Now().Add(time.Second)
	}
	return err
}
func (s *service) allow(c *OutboundClient, retry bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	trim := func(a []time.Time) []time.Time {
		for len(a) > 0 && now.Sub(a[0]) >= time.Second {
			a = a[1:]
		}
		return a
	}
	s.requests, s.retries = trim(s.requests), trim(s.retries)
	if !retry {
		s.requests = append(s.requests, now)
		return true
	}
	if len(s.retries) >= max(c.minRetries, int(float64(len(s.requests))*c.ratio)) {
		return false
	}
	s.retries = append(s.retries, now)
	return true
}
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if n, e := strconv.ParseUint(v, 10, 31); e == nil {
		return time.Duration(n) * time.Second
	}
	if t, e := http.ParseTime(v); e == nil {
		return max(0, time.Until(t))
	}
	return time.Duration(1<<63 - 1)
}

type responseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b responseBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }

func (c *OutboundClient) send(q *http.Request) (*http.Response, error) {
	if c.timeout == 0 {
		return c.rt.RoundTrip(q)
	}
	ctx, cancel := context.WithTimeout(q.Context(), c.timeout)
	r, e := c.rt.RoundTrip(q.WithContext(ctx))
	if r != nil && r.Body != nil {
		r.Body = responseBody{r.Body, cancel}
	} else {
		cancel()
	}
	return r, e
}

func (c *OutboundClient) RoundTrip(req *http.Request) (resp *http.Response, err error) {
	key := req.URL.Host
	value, _ := c.services.LoadOrStore(key, new(service))
	s := value.(*service)
	s.once.Do(func() {
		s.breaker = s
		if c.factory != nil {
			s.breaker = c.factory(key)
		}
	})
	var sent bool
	defer func() {
		if !sent && req.Body != nil {
			_ = req.Body.Close()
		}
	}()
	if contract.IsNil(s.breaker) {
		return nil, errors.New("client: nil service breaker")
	}
	canRetry := (slices.Contains(c.methods, req.Method) || req.Header.Get("Idempotency-Key") != "") && (req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)
	var last error
	err = s.breaker.Execute(req.Context(), func(ctx context.Context) error {
		s.allow(c, false)
		for i := 1; ; i++ {
			deadline, limited := ctx.Deadline()
			if limited && time.Until(deadline) < c.minBudget {
				last = context.DeadlineExceeded
				break
			}
			if last = ctx.Err(); last != nil {
				break
			}
			q := req.Clone(ctx)
			done := func(time.Duration, error) {}
			if c.sel != nil {
				n, f, e := c.sel.Select(ctx, key, FilterProtocol(req.URL.Scheme))
				if e != nil {
					last = e
					break
				}
				done = f
				dest, e := url.Parse(n.Endpoint)
				if e != nil || dest.Host == "" {
					last = errors.New("client: invalid endpoint")
					done(0, last)
					break
				}
				q.URL.Host = dest.Host
			}
			if sent && req.GetBody != nil {
				q.Body, last = req.GetBody()
				if last != nil {
					done(0, last)
					break
				}
			}
			if q.Header == nil {
				q.Header = make(http.Header)
			}
			inject(ctx, q.Header, c.prop)
			start := time.Now()
			sent = true
			resp, last = c.send(q)
			transient := errors.Is(last, syscall.ECONNRESET)
			wait := time.Duration(0)
			if resp != nil {
				transient = resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504
				wait = retryAfter(resp.Header.Get("Retry-After"))
			}
			done(time.Since(start), last)
			if !canRetry || i >= c.attempts || !(transient || resp != nil && resp.StatusCode == 429) || wait > c.maxWait || limited && time.Until(deadline)-wait < c.minBudget || !s.allow(c, true) {
				if transient {
					return errTransient
				}
				break
			}
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			resp = nil
			if wait > 0 {
				select {
				case <-ctx.Done():
					last = ctx.Err()
					return nil
				case <-time.After(wait):
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errTransient) {
		return nil, err
	}
	return resp, last
}
