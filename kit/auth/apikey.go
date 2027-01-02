// Package auth provides a rotatable APIKeyVerifier and RBAC helpers.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// ErrUnauthenticated is wrapped by APIKeyVerifier when credentials are missing or invalid.
var ErrUnauthenticated = contract.NewError(contract.KindUnauthenticated, "", "unauthenticated")

// APIKeyEntry defines a single API key (or its hex-encoded SHA-256 Digest) and
// the Principal granted when it matches.
type APIKeyEntry struct {
	Key, Digest, Subject, Tenant string
	Roles, Perms                 []string
}

// APIKeyOption configures an APIKeyVerifier key set during construction or rotation.
type APIKeyOption func(*apiKeySet) error

type keyRecord struct {
	digest    [32]byte
	principal contract.Principal
}

type apiKeySet struct {
	header  string
	records []keyRecord
}

// WithHeader overrides the HTTP header read for API keys (default "X-API-Key").
func WithHeader(name string) APIKeyOption {
	trimmed := strings.TrimSpace(name)
	return contract.CheckedOption(trimmed != "", "auth: empty header", func(s *apiKeySet) { s.header = trimmed })
}

// WithKey adds an API key or SHA-256 hex digest to the verifier key set.
// Callers must supply exactly one of Key (>=16 bytes) or Digest (64 hex chars),
// and duplicate keys are rejected without echoing key material.
func WithKey(e APIKeyEntry) APIKeyOption {
	return func(s *apiKeySet) error {
		e.Key = strings.TrimSpace(e.Key)
		e.Digest = strings.TrimSpace(e.Digest)
		e.Subject = strings.TrimSpace(e.Subject)
		if e.Subject == "" {
			return errors.New("auth: empty subject")
		}
		if e.Key != "" && e.Digest != "" {
			return errors.New("auth: specify either key or digest, not both")
		}
		var sum [32]byte
		if len(e.Key) >= 16 {
			sum = sha256.Sum256([]byte(e.Key))
		} else if raw, err := hex.DecodeString(strings.ToLower(e.Digest)); err == nil && e.Key == "" && len(raw) == 32 {
			copy(sum[:], raw)
		} else {
			return errors.New("auth: invalid key or digest")
		}
		for _, rec := range s.records {
			if subtle.ConstantTimeCompare(sum[:], rec.digest[:]) == 1 {
				return errors.New("auth: duplicate API key")
			}
		}
		p := contract.Principal{
			Subject: e.Subject,
			Tenant:  e.Tenant,
			Roles:   slices.Clone(e.Roles),
			Claims:  map[string]any{"auth": "api-key"},
		}
		if len(e.Perms) > 0 {
			p.Perms = make(map[string]struct{}, len(e.Perms))
			for _, perm := range e.Perms {
				p.Perms[perm] = struct{}{}
			}
		}
		s.records = append(s.records, keyRecord{digest: sum, principal: p})
		return nil
	}
}

// APIKeyVerifier authenticates API keys in constant time and supports atomic rotation.
type APIKeyVerifier struct {
	mu  sync.Mutex
	cur atomic.Pointer[apiKeySet]
}

var _ contract.AuthVerifier = (*APIKeyVerifier)(nil)

// NewAPIKeyVerifier builds an APIKeyVerifier configured with at least one key.
func NewAPIKeyVerifier(opts ...APIKeyOption) (*APIKeyVerifier, error) {
	v := &APIKeyVerifier{}
	if err := v.rotateLocked("X-API-Key", opts); err != nil {
		return nil, err
	}
	return v, nil
}

// Rotate atomically replaces the active key set. Concurrent Rotate calls are serialized.
func (v *APIKeyVerifier) Rotate(opts ...APIKeyOption) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	hdr := "X-API-Key"
	if cur := v.cur.Load(); cur != nil && cur.header != "" {
		hdr = cur.header
	}
	return v.rotateLocked(hdr, opts)
}

func (v *APIKeyVerifier) rotateLocked(hdr string, opts []APIKeyOption) error {
	s := &apiKeySet{header: hdr}
	if err := contract.ApplyOptions(s, opts, "auth: nil option"); err != nil {
		return err
	}
	if len(s.records) == 0 {
		return errors.New("auth: key required")
	}
	v.cur.Store(s)
	return nil
}

// Verify adapts Authenticate to contract.AuthVerifier for HTTP requests.
func (v *APIKeyVerifier) Verify(ctx context.Context, r *http.Request) (contract.Principal, error) {
	return contract.AuthenticatorToHTTP(v, "").Verify(ctx, r)
}

// Authenticate validates API key credentials from the configured header or
// Authorization: ApiKey header in constant time.
func (v *APIKeyVerifier) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	s := v.cur.Load()
	if s == nil {
		return contract.Principal{}, fmt.Errorf("%w: verifier not initialized", ErrUnauthenticated)
	}
	key := c.Get(s.header)
	if key == "" && strings.EqualFold(c.Scheme, "apiKey") {
		if auth := c.Get("authorization"); auth == "" {
			key = c.Token
		} else if sc, tok, ok := strings.Cut(auth, " "); ok && strings.EqualFold(sc, "apiKey") {
			key = tok
		}
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return contract.Principal{}, fmt.Errorf("%w: missing %s", ErrUnauthenticated, s.header)
	}
	if len(key) > 4096 {
		return contract.Principal{}, fmt.Errorf("%w: invalid API key", ErrUnauthenticated)
	}
	sum := sha256.Sum256([]byte(key))
	var found *contract.Principal
	for _, rec := range s.records {
		if subtle.ConstantTimeCompare(sum[:], rec.digest[:]) == 1 {
			p := rec.principal.Clone()
			found = &p
		}
	}
	if found == nil {
		return contract.Principal{}, fmt.Errorf("%w: invalid API key", ErrUnauthenticated)
	}
	return *found, nil
}

// RequireRole returns HTTP middleware requiring the principal to hold role.
func RequireRole(role string) func(http.Handler) http.Handler {
	return RequireRoleCodec(role, nil)
}

// RequirePerm returns HTTP middleware requiring the principal to hold perm.
func RequirePerm(perm string) func(http.Handler) http.Handler {
	return RequirePermCodec(perm, nil)
}

// RequireRoleCodec uses the standard JSON error response if codec is nil.
// An empty or whitespace-only role fails closed for every request.
func RequireRoleCodec(role string, codec httpx.ErrorCodec) func(http.Handler) http.Handler {
	return rbac(role, contract.Principal.HasRole, codec)
}

// RequirePermCodec uses the standard JSON error response if codec is nil.
// An empty or whitespace-only perm fails closed for every request.
func RequirePermCodec(perm string, codec httpx.ErrorCodec) func(http.Handler) http.Handler {
	return rbac(perm, contract.Principal.HasPerm, codec)
}

type committedWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *committedWriter) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *committedWriter) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

func (w *committedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func rbac(
	name string, allowed func(contract.Principal, string) bool, codec httpx.ErrorCodec,
) func(http.Handler) http.Handler {
	name = strings.TrimSpace(name)
	if contract.IsNil(codec) {
		codec = httpx.NewJSONErrorCodec()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			p, ok := contract.PrincipalFromContext(ctx)
			if name != "" && ok && allowed(p, name) {
				next.ServeHTTP(w, r)
				return
			}
			kind, msg := contract.KindUnauthenticated, "unauthenticated"
			if ok {
				kind, msg = contract.KindForbidden, "forbidden"
			}
			ce := contract.NewError(kind, "", msg)
			cw := &committedWriter{ResponseWriter: w}
			err := codec.EncodeError(
				cw, r, ce, ce.HTTPStatus(),
				contract.RequestIDFromContext(ctx), contract.TraceIDFromContext(ctx),
			)
			if err != nil {
				slog.ErrorContext(ctx, "auth: encode error failed", "err", err)
				if !cw.wrote {
					w.WriteHeader(ce.HTTPStatus())
				}
			}
		})
	}
}
