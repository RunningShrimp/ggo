package resilience

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"time"
)

type RetryOption func(*retryCfg) error
type retryCfg struct {
	maxAttempts         int
	baseDelay, maxDelay time.Duration
	idempotent          bool
	isRetryable         func(error) bool
	onRetry             func(int, error, time.Duration)
}

func ropt(ok bool, msg string, fn func(*retryCfg)) RetryOption {
	return func(c *retryCfg) error {
		if !ok {
			return errors.New(msg)
		}
		fn(c)
		return nil
	}
}
func WithMaxAttempts(n int) RetryOption {
	return ropt(n >= 1, "resilience: maxAttempts < 1", func(c *retryCfg) { c.maxAttempts = n })
}
func WithBaseDelay(d time.Duration) RetryOption {
	return ropt(d >= 0, "resilience: baseDelay < 0", func(c *retryCfg) { c.baseDelay = d })
}
func WithMaxDelay(d time.Duration) RetryOption {
	return ropt(d >= 0, "resilience: maxDelay < 0", func(c *retryCfg) { c.maxDelay = d })
}
func WithIdempotent(v bool) RetryOption {
	return ropt(true, "", func(c *retryCfg) { c.idempotent = v })
}
func WithIsRetryable(fn func(error) bool) RetryOption {
	return ropt(true, "", func(c *retryCfg) { c.isRetryable = fn })
}
func WithOnRetry(fn func(int, error, time.Duration)) RetryOption {
	return ropt(true, "", func(c *retryCfg) { c.onRetry = fn })
}

func parseRetry(opts []RetryOption) (retryCfg, error) {
	c := retryCfg{maxAttempts: 1, baseDelay: 50 * time.Millisecond, maxDelay: 2 * time.Second}
	for _, o := range opts {
		if o == nil {
			return c, errors.New("resilience: nil option")
		}
		if err := o(&c); err != nil {
			return c, err
		}
	}
	if !c.idempotent {
		return c, errors.New("resilience: retry requires Idempotent=true")
	}
	return c, nil
}

func Retry(ctx context.Context, fn func(context.Context, int) error, opts ...RetryOption) error {
	if ctx == nil {
		return errors.New("resilience: nil context")
	}
	c, err := parseRetry(opts)
	if err != nil {
		return err
	}
	limit := min(c.baseDelay, c.maxDelay)
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == c.maxAttempts || (c.isRetryable != nil && !c.isRetryable(err)) {
			return err
		}
		var d time.Duration
		if limit > 0 {
			d = time.Duration(rand.Int64N(int64(limit)))
		}
		if c.onRetry != nil {
			c.onRetry(attempt, err, d)
		}
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		limit += min(limit, c.maxDelay-limit)
	}
}

type OutboundOption func(*outboundRT) error

func WithOutboundBreaker(b *CircuitBreaker) OutboundOption {
	return func(rt *outboundRT) error { rt.breaker = b; return nil }
}
func WithAttemptTimeout(d time.Duration) OutboundOption {
	return func(rt *outboundRT) error {
		if d <= 0 {
			return errors.New("resilience: attemptTimeout <= 0")
		}
		rt.attemptTimeout = d
		return nil
	}
}
func WithMinRemainingBudget(d time.Duration) OutboundOption {
	return func(rt *outboundRT) error {
		if d < 0 {
			return errors.New("resilience: minRemainingBudget < 0")
		}
		rt.minBudget = d
		return nil
	}
}
func WithOutboundRetry(opts ...RetryOption) OutboundOption {
	return func(rt *outboundRT) error {
		c, err := parseRetry(opts)
		rt.retryOpts, rt.isRetryable, rt.maxAttempts, rt.hasRetry = opts, c.isRetryable, c.maxAttempts, c.maxAttempts > 1
		return err
	}
}

type outboundRT struct {
	base                      http.RoundTripper
	breaker                   *CircuitBreaker
	attemptTimeout, minBudget time.Duration
	retryOpts                 []RetryOption
	isRetryable               func(error) bool
	maxAttempts               int
	hasRetry                  bool
}

func OutboundRoundTripper(base http.RoundTripper, opts ...OutboundOption) (http.RoundTripper, error) {
	if base == nil {
		base = http.DefaultTransport
	}
	rt := &outboundRT{base: base}
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("resilience: nil option")
		}
		if err := o(rt); err != nil {
			return nil, err
		}
	}
	return rt, nil
}

var errRetryStatus = errors.New("resilience: retryable HTTP status")

func (rt *outboundRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.minBudget > 0 {
		if dl, ok := req.Context().Deadline(); ok && time.Until(dl) < rt.minBudget {
			return nil, context.DeadlineExceeded
		}
	}
	canRetry := rt.hasRetry && (req.Method == "GET" || req.Method == "HEAD" || req.Method == "OPTIONS" || req.Method == "PUT" || req.Method == "DELETE") && (req.Body == nil || req.GetBody != nil)
	var resp *http.Response
	exec := func(ctx context.Context, attempt int) error {
		aCtx := ctx
		var cancel context.CancelFunc
		keep := false
		if rt.attemptTimeout > 0 {
			aCtx, cancel = context.WithTimeout(ctx, rt.attemptTimeout)
			defer func() {
				if !keep {
					cancel()
				}
			}()
		}
		clone := req.Clone(aCtx)
		if attempt > 1 && req.GetBody != nil {
			b, err := req.GetBody()
			if err != nil {
				return err
			}
			clone.Body = b
		}
		var err error
		statusRetry := false
		do := func(c context.Context) error {
			resp, err = rt.base.RoundTrip(clone.WithContext(c))
			if err == nil && isRetryStatus(resp.StatusCode) {
				statusRetry = true
				return errRetryStatus
			}
			return err
		}
		if rt.breaker != nil {
			err = rt.breaker.Execute(aCtx, do)
		} else {
			err = do(aCtx)
		}
		if statusRetry && errors.Is(err, errRetryStatus) {
			wantsRetry := canRetry && attempt < rt.maxAttempts && (rt.isRetryable == nil || rt.isRetryable(errRetryStatus))
			if wantsRetry {
				if resp.Body != nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					_ = resp.Body.Close()
				}
				resp = nil
				return errRetryStatus
			}
			err = nil
		}
		if err == nil && cancel != nil && resp != nil && resp.Body != nil {
			keep = true
			resp.Body = cancelBody{ReadCloser: resp.Body, cancel: cancel}
		}
		return err
	}
	if !canRetry {
		return resp, exec(req.Context(), 1)
	}
	return resp, Retry(req.Context(), exec, rt.retryOpts...)
}

func isRetryStatus(code int) bool { return code == 502 || code == 503 || code == 504 }

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}
