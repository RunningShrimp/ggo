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
	"sync/atomic"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

var ErrUnauthenticated = errors.New("auth: unauthenticated")

type APIKeyEntry struct {
	Key, Digest, Subject, Tenant string
	Roles, Perms                 []string
}
type APIKeyOption func(*apiKeySet) error
type keyRecord struct {
	digest    [32]byte
	principal contract.Principal
}
type apiKeySet struct {
	header  string
	records []keyRecord
}

func WithHeader(name string) APIKeyOption {
	return func(s *apiKeySet) error {
		if name == "" {
			return errors.New("auth: empty header")
		}
		s.header = name
		return nil
	}
}
func WithKey(e APIKeyEntry) APIKeyOption {
	return func(s *apiKeySet) error {
		var sum [32]byte
		if len(e.Key) >= 16 {
			sum = sha256.Sum256([]byte(e.Key))
		} else if raw, err := hex.DecodeString(strings.ToLower(e.Digest)); err == nil && e.Key == "" && len(raw) == 32 {
			copy(sum[:], raw)
		} else {
			return errors.New("auth: invalid key or digest")
		}
		p := contract.Principal{Subject: e.Subject, Tenant: e.Tenant, Roles: slices.Clone(e.Roles), Claims: map[string]any{"auth": "api-key"}}
		if len(e.Perms) > 0 {
			p.Perms = make(map[string]struct{}, len(e.Perms))
			for _, perm := range e.Perms {
				p.Perms[perm] = struct{}{}
			}
		}
		s.records = append(s.records, keyRecord{sum, p})
		return nil
	}
}

type APIKeyVerifier struct{ cur atomic.Pointer[apiKeySet] }

var _ contract.AuthVerifier = (*APIKeyVerifier)(nil)

func NewAPIKeyVerifier(opts ...APIKeyOption) (*APIKeyVerifier, error) {
	v := &APIKeyVerifier{}
	return v, v.rotate("X-API-Key", opts)
}
func (v *APIKeyVerifier) Rotate(opts ...APIKeyOption) error {
	return v.rotate(v.cur.Load().header, opts)
}
func (v *APIKeyVerifier) rotate(hdr string, opts []APIKeyOption) error {
	s := &apiKeySet{header: hdr}
	for _, o := range opts {
		if o == nil {
			return errors.New("auth: nil option")
		}
		if err := o(s); err != nil {
			return err
		}
	}
	if len(s.records) == 0 {
		return errors.New("auth: key required")
	}
	v.cur.Store(s)
	return nil
}
func (v *APIKeyVerifier) Verify(ctx context.Context, r *http.Request) (contract.Principal, error) {
	return contract.AuthenticatorToHTTP(v, "").Verify(ctx, r)
}
func (v *APIKeyVerifier) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	s := v.cur.Load()
	key := c.Get(s.header)
	if key == "" && c.Get("authorization") == "" && strings.EqualFold(c.Scheme, "apiKey") {
		key = c.Token
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return contract.Principal{}, fmt.Errorf("%w: missing %s", ErrUnauthenticated, s.header)
	}
	sum, found := sha256.Sum256([]byte(key)), (*contract.Principal)(nil)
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

func RequireRole(role string) func(http.Handler) http.Handler { return RequireRoleCodec(role, nil) }
func RequirePerm(perm string) func(http.Handler) http.Handler { return RequirePermCodec(perm, nil) }

// RequireRoleCodec uses the standard JSON error response if codec is nil.
func RequireRoleCodec(role string, codec spi.ErrorCodec) func(http.Handler) http.Handler {
	return rbac(role, contract.Principal.HasRole, codec)
}

// RequirePermCodec uses the standard JSON error response if codec is nil.
func RequirePermCodec(perm string, codec spi.ErrorCodec) func(http.Handler) http.Handler {
	return rbac(perm, contract.Principal.HasPerm, codec)
}
func rbac(name string, allowed func(contract.Principal, string) bool, codec spi.ErrorCodec) func(http.Handler) http.Handler {
	if contract.IsNil(codec) {
		codec = spi.NewJSONErrorCodec()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			p, ok := contract.PrincipalFromContext(ctx)
			if ok && allowed(p, name) {
				next.ServeHTTP(w, r)
				return
			}
			kind, msg := contract.KindUnauthenticated, "unauthenticated"
			if ok {
				kind, msg = contract.KindForbidden, "forbidden"
			}
			ce := contract.NewError(kind, "", msg)
			if err := codec.EncodeError(w, r, ce, ce.HTTPStatus(), contract.RequestIDFromContext(ctx), contract.TraceIDFromContext(ctx)); err != nil {
				slog.ErrorContext(ctx, "auth: encode error failed", "err", err)
				w.WriteHeader(ce.HTTPStatus())
			}
		})
	}
}
