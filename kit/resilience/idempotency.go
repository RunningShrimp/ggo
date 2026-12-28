package resilience

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

type idempotencyCfg struct {
	store      spi.IdempotencyStore
	header     string
	keyLen     int
	limit      int64
	ttl, lease time.Duration
	open       bool
	headers    []string
	scope      func(context.Context, string) string
	factory    func(string) any
}
type IdempotencyOption func(*idempotencyCfg) error

func WithIdempotencyStore(s spi.IdempotencyStore) IdempotencyOption {
	return contract.CheckedOption(!contract.IsNil(s), "nil store", func(c *idempotencyCfg) { c.store = s })
}
func WithIdempotencyHeader(name string) IdempotencyOption {
	return contract.CheckedOption(name != "", "empty header", func(c *idempotencyCfg) { c.header = http.CanonicalHeaderKey(name) })
}
func WithIdempotencyMaxKeyLen(n int) IdempotencyOption {
	return contract.CheckedOption(n > 0, "invalid key limit", func(c *idempotencyCfg) { c.keyLen = n })
}
func WithIdempotencyTTL(d time.Duration) IdempotencyOption {
	return contract.CheckedOption(d > 0, "invalid ttl", func(c *idempotencyCfg) { c.ttl = d })
}
func WithIdempotencyLeaseTTL(d time.Duration) IdempotencyOption {
	return contract.CheckedOption(d > 0, "invalid lease", func(c *idempotencyCfg) { c.lease = d })
}
func WithIdempotencyMaxBodyBytes(n int64) IdempotencyOption {
	return contract.CheckedOption(n > 0, "invalid body limit", func(c *idempotencyCfg) { c.limit = n })
}
func WithIdempotencyFailOpen(open bool) IdempotencyOption {
	return contract.CheckedOption(true, "", func(c *idempotencyCfg) { c.open = open })
}
func WithIdempotencyAllowHeaders(keys ...string) IdempotencyOption {
	return contract.CheckedOption(true, "", func(c *idempotencyCfg) { c.headers = slices.Clone(keys) })
}
func WithIdempotencyScopeFunc(fn func(context.Context, string) string) IdempotencyOption {
	return contract.CheckedOption(fn != nil, "nil scope", func(c *idempotencyCfg) { c.scope = fn })
}
func WithIdempotencyResponseFactory(fn func(string) any) IdempotencyOption {
	return contract.CheckedOption(fn != nil, "nil factory", func(c *idempotencyCfg) { c.factory = fn })
}

func idempotency(opts []IdempotencyOption) (*idempotencyCfg, error) {
	c := &idempotencyCfg{header: "Idempotency-Key", keyLen: 128, limit: 1 << 20, ttl: 24 * time.Hour, lease: 30 * time.Second, headers: []string{"Content-Type"}, scope: func(ctx context.Context, _ string) string {
		p, _ := contract.PrincipalFromContext(ctx)
		return url.QueryEscape(contract.TenantFromContext(ctx)) + ":" + url.QueryEscape(p.Subject)
	}}
	if err := contract.ApplyOptions(c, opts, "nil idempotency option"); err != nil {
		return nil, err
	}
	if c.store == nil {
		return nil, errors.New("resilience: idempotency store required")
	}
	return c, nil
}
func bypass(method string, get func(string) string) bool {
	return method == "GET" || method == "HEAD" || method == "OPTIONS" ||
		strings.EqualFold(get("Upgrade"), "websocket") || strings.Contains(strings.ToLower(get("Transfer-Encoding")), "chunked") ||
		strings.Contains(strings.ToLower(get("Accept")+","+get("Content-Type")), "text/event-stream")
}

func (c *idempotencyCfg) run(ctx context.Context, key, method, op, ct string, body []byte, call func(*spi.IdempotencyRecord) error) (*spi.IdempotencyRecord, error) {
	if key == "" || len(key) > c.keyLen || strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return nil, contract.NewError(contract.KindInvalidArgument, "INVALID_IDEMPOTENCY_KEY", "invalid idempotency key")
	}
	if media, params, err := mime.ParseMediaType(ct); err == nil {
		ct = mime.FormatMediaType(media, params)
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n", method, op, ct)
	h.Write(body)
	rec := spi.IdempotencyRecord{Key: key, RequestHash: fmt.Sprintf("%x", h.Sum(nil)), StatusCode: 200}
	scope := c.scope(ctx, op)
	hit, ok, err := c.store.Begin(ctx, scope, key, rec.RequestHash, c.lease)
	unavailable := func(e error) error {
		return contract.NewError(contract.KindUnavailable, "", "idempotency store unavailable").WithCause(e)
	}
	switch {
	case errors.Is(err, spi.ErrIdempotencyConflict):
		return nil, contract.NewError(contract.KindConflict, "IDEMPOTENCY_CONFLICT", "key reused with different payload").WithCause(err)
	case errors.Is(err, spi.ErrIdempotencyInFlight):
		return nil, contract.NewError(contract.KindConflict, "IDEMPOTENCY_IN_PROGRESS", "request already in progress").WithCause(err)
	case err == nil && !ok && hit != nil:
		return hit, nil
	case err != nil || !ok:
		if c.open {
			return nil, call(&rec)
		}
		return nil, unavailable(err)
	}
	// Keep the claim until expiry if persisting a committed result fails.
	release := true
	defer func() {
		if release {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.lease)
			defer cancel()
			_ = c.store.Release(cleanup, scope, key)
		}
	}()
	var np noPersistErr
	if err = call(&rec); err != nil && !errors.As(err, &np) || ctx.Err() != nil || rec.StatusCode >= 500 {
		return nil, err
	}
	release = false
	if errors.As(err, &np) {
		return nil, np.err
	}
	if int64(len(rec.Body)) > c.limit {
		return nil, nil
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.lease)
	defer cancel()
	if err = c.store.Complete(cleanup, scope, key, rec, c.ttl); err != nil && !c.open {
		return nil, unavailable(err)
	}
	return nil, nil
}

type noPersistErr struct{ err error }

func (e noPersistErr) Error() string { return e.err.Error() }

func IdempotencyMiddleware(opts ...IdempotencyOption) (spi.Middleware, error) {
	c, err := idempotency(opts)
	if err != nil {
		return nil, err
	}
	return func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, req any) (any, error) {
			_, raw := req.(*http.Request)
			_, stream := req.(interface{ Receive(any) error })
			if m == nil || raw || stream {
				return next(ctx, m, req)
			}
			get := func(k string) string { return m.Metadata[strings.ToLower(k)] }
			key := get(c.header)
			if c.header == "Idempotency-Key" {
				key = cmp.Or(m.IdempotencyKey, key)
			}
			method, op := m.Transport, m.Operation
			if m.Transport == "http" {
				method, op = cmp.Or(get(":method"), m.Transport), cmp.Or(get(":path"), m.Operation)
			}
			if key == "" || m.Transport == "http" && bypass(method, get) {
				return next(ctx, m, req)
			}
			if m.HasPrincipal {
				ctx = contract.ContextWithPrincipal(ctx, m.Principal)
			}
			data, e := json.Marshal(req)
			if e != nil || int64(len(data)) > c.limit {
				return nil, contract.NewError(contract.KindInvalidArgument, "INVALID_PAYLOAD", "invalid or oversized payload").WithCause(e)
			}
			var resp any
			hit, e := c.run(ctx, key, method, op, get("Content-Type"), data, func(rec *spi.IdempotencyRecord) error {
				result, err := next(ctx, m, req)
				resp = result
				if err == nil {
					if rec.Body, err = json.Marshal(result); err != nil {
						return noPersistErr{err}
					}
				}
				return err
			})
			if hit != nil {
				if m.Metadata == nil {
					m.Metadata = map[string]string{}
				}
				m.Metadata["idempotency-replayed"] = "true"
				if c.factory != nil {
					resp = c.factory(m.Operation)
				}
				if rv := reflect.ValueOf(resp); resp == nil || rv.Kind() != reflect.Pointer || rv.IsNil() {
					return nil, contract.NewError(contract.KindInternal, "IDEMPOTENCY_REPLAY_ERROR", "response factory must return a non-nil pointer")
				}
				e = json.Unmarshal(hit.Body, resp)
			}
			return resp, e
		}
	}, nil
}

// A flush or oversized response switches permanently to streaming.
type capture struct {
	http.ResponseWriter
	header http.Header
	rec    *spi.IdempotencyRecord
	limit  int64
	sent   bool
}

func (w *capture) Header() http.Header { return w.header }
func (w *capture) send() {
	if !w.sent {
		w.sent = true
		clear(w.ResponseWriter.Header())
		maps.Copy(w.ResponseWriter.Header(), w.header)
		w.header = w.ResponseWriter.Header()
		w.ResponseWriter.WriteHeader(cmp.Or(w.rec.StatusCode, 200))
		if len(w.rec.Body) > 0 {
			_, _ = w.ResponseWriter.Write(w.rec.Body)
		}
		w.rec.StatusCode = 500
	}
}
func (w *capture) Flush() { w.send(); _ = http.NewResponseController(w.ResponseWriter).Flush() }
func (w *capture) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		return
	}
	if w.rec.StatusCode == 0 {
		w.rec.StatusCode = status
		if status >= 500 || status == http.StatusSwitchingProtocols || bypass("", w.Header().Get) {
			w.send()
		}
	}
}
func (w *capture) Write(b []byte) (int, error) {
	w.WriteHeader(200)
	if int64(len(w.rec.Body))+int64(len(b)) > w.limit {
		w.send()
	}
	if w.sent {
		return w.ResponseWriter.Write(b)
	}
	w.rec.Body = append(w.rec.Body, b...)
	return len(b), nil
}
func IdempotencyHTTPMiddleware(opts ...IdempotencyOption) (func(http.Handler) http.Handler, error) {
	c, err := idempotency(opts)
	if err != nil {
		return nil, err
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			keys := r.Header.Values(c.header)
			if len(keys) == 0 || bypass(r.Method, r.Header.Get) || slices.Contains(r.TransferEncoding, "chunked") {
				next.ServeHTTP(w, r)
				return
			}
			if len(keys) != 1 {
				http.Error(w, "INVALID_IDEMPOTENCY_KEY", 400)
				return
			}
			if r.Body == nil {
				r.Body = http.NoBody
			}
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, c.limit))
			if err != nil {
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
				} else {
					http.Error(w, "invalid body", 400)
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			out := &capture{ResponseWriter: w, header: w.Header().Clone(), limit: c.limit}
			hit, err := c.run(r.Context(), keys[0], r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), data, func(rec *spi.IdempotencyRecord) error {
				out.rec = rec
				rec.StatusCode = 0
				next.ServeHTTP(out, r)
				out.WriteHeader(200)
				rec.Headers = map[string]string{}
				for _, k := range c.headers {
					if v := out.Header().Get(k); v != "" {
						rec.Headers[k] = v
					}
				}
				return nil
			})
			if err != nil {
				ce, status := contract.ResolveError(err, nil)
				if errors.Is(err, spi.ErrIdempotencyInFlight) {
					w.Header().Set("Retry-After", "1")
				}
				http.Error(w, ce.Code(), status)
				return
			}
			if hit != nil {
				for _, k := range c.headers {
					if v := hit.Headers[k]; v != "" {
						w.Header().Set(k, v)
					}
				}
				w.Header().Set("Idempotency-Replayed", "true")
				w.WriteHeader(hit.StatusCode)
				_, _ = w.Write(hit.Body)
				return
			}
			out.send()
		})
	}, nil
}
