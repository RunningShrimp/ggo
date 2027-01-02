package resilience

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

// HTTPStatusError reports a 5xx HTTP response status observed by OutboundRoundTripper.
type HTTPStatusError struct {
	StatusCode int
}

// Error returns a concise description of the HTTP status failure.
func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("resilience: upstream HTTP status %d", e.StatusCode)
}

type nonRetryableErr struct {
	err error
}

func (e nonRetryableErr) Error() string { return e.err.Error() }

func (e nonRetryableErr) Unwrap() error { return e.err }

func unwrapNoRetry(err error) error {
	var nr nonRetryableErr
	if errors.As(err, &nr) {
		return nr.err
	}
	return err
}

// RetryOption configures Retry and OutboundRoundTripper retry behavior.
type RetryOption func(*retryCfg) error

type retryCfg struct {
	maxAttempts int
	baseDelay   time.Duration
	maxDelay    time.Duration
	idempotent  bool
	isRetryable func(error) bool
	onRetry     func(int, error, time.Duration)
}

// WithMaxAttempts sets the maximum number of attempts including the initial call.
func WithMaxAttempts(n int) RetryOption {
	return contract.CheckedOption(n >= 1, "resilience: maxAttempts < 1", func(c *retryCfg) { c.maxAttempts = n })
}

// WithBaseDelay sets the initial exponential backoff upper bound.
func WithBaseDelay(d time.Duration) RetryOption {
	return contract.CheckedOption(d >= 0, "resilience: baseDelay < 0", func(c *retryCfg) { c.baseDelay = d })
}

// WithMaxDelay sets the maximum exponential backoff upper bound.
func WithMaxDelay(d time.Duration) RetryOption {
	return contract.CheckedOption(d >= 0, "resilience: maxDelay < 0", func(c *retryCfg) { c.maxDelay = d })
}

// WithIdempotent explicitly declares that the retried operation is safe to retry.
func WithIdempotent(v bool) RetryOption {
	return contract.CheckedOption(true, "", func(c *retryCfg) { c.idempotent = v })
}

// WithIsRetryable customizes which errors are eligible for retry.
func WithIsRetryable(fn func(error) bool) RetryOption {
	return contract.CheckedOption(true, "", func(c *retryCfg) { c.isRetryable = fn })
}

// WithOnRetry registers a callback invoked before each retry backoff sleep.
// Panics in the callback are recovered and logged.
func WithOnRetry(fn func(int, error, time.Duration)) RetryOption {
	return contract.CheckedOption(true, "", func(c *retryCfg) { c.onRetry = fn })
}

func parseRetry(opts []RetryOption) (retryCfg, error) {
	c := retryCfg{
		maxAttempts: 1,
		baseDelay:   50 * time.Millisecond,
		maxDelay:    2 * time.Second,
	}
	if err := contract.ApplyOptions(&c, opts, "resilience: nil option"); err != nil {
		return c, err
	}
	if !c.idempotent {
		return c, errors.New("resilience: retry requires Idempotent=true")
	}
	if c.baseDelay > c.maxDelay {
		return c, errors.New("resilience: baseDelay > maxDelay")
	}
	return c, nil
}

func callOnRetry(fn func(int, error, time.Duration), attempt int, err error, delay time.Duration) {
	if fn == nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			slog.Error("resilience: retry onRetry panic", "attempt", attempt, "panic", p)
		}
	}()
	fn(attempt, err, delay)
}

func retryLoop(
	ctx context.Context,
	fn func(context.Context, int) error,
	c retryCfg,
	extraRetryable func(error) bool,
) error {
	limit := c.baseDelay
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		var nr nonRetryableErr
		if errors.As(err, &nr) {
			return nr.err
		}
		retryable := !errors.Is(err, ErrCircuitOpen)
		if retryable {
			if extraRetryable != nil {
				retryable = extraRetryable(err)
			} else if c.isRetryable != nil {
				retryable = c.isRetryable(err)
			}
		}
		if attempt == c.maxAttempts || !retryable {
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		var d time.Duration
		if limit > 0 {
			d = time.Duration(rand.Int64N(int64(limit)))
		}
		callOnRetry(c.onRetry, attempt, err, d)
		if d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		limit += min(limit, c.maxDelay-limit)
	}
}

// Retry invokes fn with full-jitter exponential backoff according to opts.
func Retry(ctx context.Context, fn func(context.Context, int) error, opts ...RetryOption) error {
	if ctx == nil || fn == nil {
		return errors.New("resilience: nil context or callback")
	}
	c, err := parseRetry(opts)
	if err != nil {
		return err
	}
	return retryLoop(ctx, fn, c, nil)
}

// OutboundOption configures OutboundRoundTripper.
type OutboundOption func(*outboundRT) error

// WithOutboundBreaker wraps each attempt with b.
func WithOutboundBreaker(b *CircuitBreaker) OutboundOption {
	return func(rt *outboundRT) error { rt.breaker = b; return nil }
}

// WithAttemptTimeout sets a per-attempt deadline applied to each upstream RoundTrip.
func WithAttemptTimeout(d time.Duration) OutboundOption {
	return contract.CheckedOption(d > 0, "resilience: attemptTimeout <= 0", func(rt *outboundRT) { rt.attemptTimeout = d })
}

// WithMinRemainingBudget fails fast with context.DeadlineExceeded when less than d remains
// before any attempt starts.
func WithMinRemainingBudget(d time.Duration) OutboundOption {
	return contract.CheckedOption(d >= 0, "resilience: minRemainingBudget < 0", func(rt *outboundRT) { rt.minBudget = d })
}

// WithOutboundRetry configures retries for idempotent HTTP requests.
func WithOutboundRetry(opts ...RetryOption) OutboundOption {
	return func(rt *outboundRT) error {
		c, err := parseRetry(opts)
		if err != nil {
			return err
		}
		rt.retryCfg = c
		return nil
	}
}

type outboundRT struct {
	base           http.RoundTripper
	breaker        *CircuitBreaker
	attemptTimeout time.Duration
	minBudget      time.Duration
	retryCfg       retryCfg
}

// OutboundRoundTripper wraps base with deadline budgets, optional circuit breaking,
// and retries for idempotent requests.
func OutboundRoundTripper(base http.RoundTripper, opts ...OutboundOption) (http.RoundTripper, error) {
	if contract.IsNil(base) {
		base = http.DefaultTransport
	}
	rt := &outboundRT{base: base}
	if err := contract.ApplyOptions(rt, opts, "resilience: nil option"); err != nil {
		return nil, err
	}
	return rt, nil
}

func isIdempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isBreakerStatus(code int) bool { return code >= 500 && code <= 599 }

func isRetryStatus(code int) bool { return code == 502 || code == 503 || code == 504 }

func isTransientTransportErr(parentCtx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) && parentCtx.Err() == nil {
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}

func (rt *outboundRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("resilience: nil request or URL")
	}
	firstSent := false
	defer func() {
		if !firstSent && req.Body != nil && req.Body != http.NoBody {
			_ = req.Body.Close()
		}
	}()

	method := cmp.Or(req.Method, http.MethodGet)
	canRetry := rt.retryCfg.maxAttempts > 1 &&
		isIdempotentMethod(method) &&
		(req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)

	var resp *http.Response
	exec := func(ctx context.Context, attempt int) error {
		if rt.minBudget > 0 {
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < rt.minBudget {
				return nonRetryableErr{err: context.DeadlineExceeded}
			}
		}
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
		var rewoundBody io.ReadCloser
		var err error
		if attempt > 1 && req.GetBody != nil {
			rewoundBody, err = req.GetBody()
			if err != nil {
				return nonRetryableErr{err: err}
			}
			clone.Body = rewoundBody
		}
		attemptSent := false
		defer func() {
			if !attemptSent && rewoundBody != nil && rewoundBody != http.NoBody {
				_ = rewoundBody.Close()
			}
		}()

		var statusErr *HTTPStatusError
		do := func(c context.Context) error {
			attemptSent = true
			if attempt == 1 {
				firstSent = true
			}
			r, callErr := rt.base.RoundTrip(clone.WithContext(c))
			if callErr != nil {
				if r != nil && r.Body != nil {
					_ = r.Body.Close()
				}
				resp = nil
				return callErr
			}
			resp = r
			if resp != nil && isBreakerStatus(resp.StatusCode) {
				statusErr = &HTTPStatusError{StatusCode: resp.StatusCode}
				return statusErr
			}
			return nil
		}
		if rt.breaker != nil {
			err = rt.breaker.Execute(aCtx, do)
		} else {
			err = do(aCtx)
		}
		if statusErr != nil && errors.Is(err, statusErr) {
			shouldRetry := isRetryStatus(statusErr.StatusCode)
			if rt.retryCfg.isRetryable != nil {
				shouldRetry = rt.retryCfg.isRetryable(statusErr)
			}
			if shouldRetry && canRetry && attempt < rt.retryCfg.maxAttempts {
				if resp.Body != nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					_ = resp.Body.Close()
				}
				resp = nil
				return statusErr
			}
			err = nil
		}
		if err == nil && cancel != nil && resp != nil && resp.Body != nil {
			keep = true
			if rw, ok := resp.Body.(io.ReadWriteCloser); ok && resp.StatusCode == http.StatusSwitchingProtocols {
				resp.Body = cancelRWBody{ReadWriteCloser: rw, cancel: cancel}
			} else {
				resp.Body = cancelBody{ReadCloser: resp.Body, cancel: cancel}
			}
		}
		return err
	}

	parentCtx := req.Context()
	if !canRetry {
		return resp, unwrapNoRetry(exec(parentCtx, 1))
	}
	err := retryLoop(parentCtx, exec, rt.retryCfg, func(err error) bool {
		if rt.retryCfg.isRetryable != nil {
			return rt.retryCfg.isRetryable(err)
		}
		if se, ok := errors.AsType[*HTTPStatusError](err); ok {
			return isRetryStatus(se.StatusCode)
		}
		return isTransientTransportErr(parentCtx, err)
	})
	return resp, err
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

type cancelRWBody struct {
	io.ReadWriteCloser
	cancel context.CancelFunc
}

func (b cancelRWBody) Close() error {
	err := b.ReadWriteCloser.Close()
	b.cancel()
	return err
}
