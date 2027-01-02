package auth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/kit/auth"
)

func TestAuthAndResilienceErrorCodecJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		mw   func(http.Handler) http.Handler
		kind contract.ErrorKind
	}{
		{"anonymous role", auth.RequireRole("writer"), contract.KindUnauthenticated},
		{"missing permission", auth.RequirePerm("write"), contract.KindForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := contract.ContextWithRequestID(contract.ContextWithTraceID(t.Context(), "tid"), "rid")
			if tc.kind == contract.KindForbidden {
				ctx = contract.ContextWithPrincipal(ctx, contract.Principal{Subject: "reader"})
			}
			w := httptest.NewRecorder()
			h := tc.mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("denied request reached handler") }))
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/", nil))
			var response struct{ Error map[string]string }
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatalf("invalid JSON: %q (%v)", w.Body.String(), err)
			}
			e := response.Error
			if w.Code != tc.kind.HTTPStatus() || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || w.Header().Get("X-Content-Type-Options") != "nosniff" || e["code"] != tc.kind.DefaultCode() || e["message"] == "" || e["request_id"] != "rid" || e["trace_id"] != "tid" {
				t.Fatalf("error response %d %v %v", w.Code, w.Header(), e)
			}
		})
	}
}

type roleCodec struct{ calls int }

func (c *roleCodec) EncodeError(w http.ResponseWriter, _ *http.Request, ce *contract.Error, status int, rid, tid string) error {
	c.calls++
	w.WriteHeader(status)
	_, err := w.Write([]byte(ce.Code() + "/" + rid + "/" + tid))
	return err
}

func TestRBACCustomErrorCodec(t *testing.T) {
	ctx := contract.ContextWithRequestID(contract.ContextWithTraceID(t.Context(), "tid"), "rid")
	c := new(roleCodec)
	for _, tc := range []struct {
		name string
		mw   func(http.Handler) http.Handler
		code int
		body string
	}{
		{"role", auth.RequireRoleCodec("writer", c), 401, "UNAUTHENTICATED/rid/tid"},
		{"permission", auth.RequirePermCodec("write", c), 403, "FORBIDDEN/rid/tid"},
		{"typed nil defaults", auth.RequireRoleCodec("writer", (*roleCodec)(nil)), 401, `"code":"UNAUTHENTICATED"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
			if tc.code == 403 {
				req = req.WithContext(contract.ContextWithPrincipal(ctx, contract.Principal{}))
			}
			w := httptest.NewRecorder()
			tc.mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("denied request reached handler") })).ServeHTTP(w, req)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("got %d %s", w.Code, w.Body.String())
			}
		})
	}
	if c.calls != 2 {
		t.Errorf("custom codec called %d times", c.calls)
	}
}

type failingCodec struct{ writeFirst bool }

func (f failingCodec) EncodeError(
	w http.ResponseWriter, _ *http.Request, _ *contract.Error, status int, _, _ string,
) error {
	if f.writeFirst {
		w.WriteHeader(http.StatusTeapot)
	}
	return errors.New("encode failed")
}

func TestAPIKeyZeroValueConcurrencyDuplicatesAndRBACEdges(t *testing.T) {
	// Zero-value APIKeyVerifier does not panic in Authenticate or Rotate.
	zero := &auth.APIKeyVerifier{}
	if _, err := zero.Authenticate(t.Context(), contract.Credentials{}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("zero Authenticate err = %v, want ErrUnauthenticated", err)
	}
	if err := zero.Rotate(auth.WithKey(auth.APIKeyEntry{Key: "rotated-zero-key-123456", Subject: "svc"})); err != nil {
		t.Fatalf("zero Rotate failed: %v", err)
	}

	// Concurrent Rotate calls must be race-free.
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("rotate panic: %v", r)
				}
			}()
			k := "concurrent-rotate-key-" + strings.Repeat("a", 8) + string(rune('0'+(i%10)))
			_ = zero.Rotate(auth.WithKey(auth.APIKeyEntry{Key: k, Subject: "svc"}))
		})
	}
	wg.Wait()

	// Oversized key (> 4096 bytes) rejected before SHA-256 hashing.
	if _, err := zero.Authenticate(t.Context(), contract.Credentials{
		Scheme: "apiKey",
		Token:  strings.Repeat("x", 4097),
	}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("oversized key err = %v, want ErrUnauthenticated", err)
	}

	// Reject whitespace-only header, both Key+Digest, and duplicate key/digest.
	if _, err := auth.NewAPIKeyVerifier(
		auth.WithHeader("   "),
		auth.WithKey(auth.APIKeyEntry{Key: "valid-key-1234567890", Subject: "svc"}),
	); err == nil {
		t.Fatal("expected whitespace-only header rejected")
	}
	rawKey := "unique-api-key-1234567890"
	sum := sha256.Sum256([]byte(rawKey))
	hexDigest := hex.EncodeToString(sum[:])
	if _, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{
		Key:     rawKey,
		Digest:  hexDigest,
		Subject: "svc",
	})); err == nil {
		t.Fatal("expected both Key and Digest rejected")
	}
	if _, err := auth.NewAPIKeyVerifier(
		auth.WithKey(auth.APIKeyEntry{Key: rawKey, Subject: "svc1"}),
		auth.WithKey(auth.APIKeyEntry{Digest: hexDigest, Subject: "svc2"}),
	); err == nil {
		t.Fatal("expected duplicate key/digest rejected")
	}

	// Empty role/perm fails closed even if principal carries empty string.
	p := contract.Principal{Subject: "u", Roles: []string{""}, Perms: map[string]struct{}{"": {}}}
	req := httptest.NewRequest("GET", "/", nil)
	req = req.WithContext(contract.ContextWithPrincipal(req.Context(), p))
	for _, mw := range []func(http.Handler) http.Handler{
		auth.RequireRole(""),
		auth.RequireRole("   "),
		auth.RequirePerm(""),
		auth.RequirePerm("   "),
	} {
		w := httptest.NewRecorder()
		mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("empty role/perm allowed access")
		})).ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("empty role/perm status = %d, want 403", w.Code)
		}
	}

	// EncodeError failing after committing headers must not call WriteHeader again.
	wCommitted := httptest.NewRecorder()
	auth.RequireRoleCodec("admin", failingCodec{writeFirst: true})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	).ServeHTTP(wCommitted, req)
	if wCommitted.Code != http.StatusTeapot {
		t.Fatalf("committed status overwritten: got %d, want %d", wCommitted.Code, http.StatusTeapot)
	}
	wUncommitted := httptest.NewRecorder()
	auth.RequireRoleCodec("admin", failingCodec{writeFirst: false})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	).ServeHTTP(wUncommitted, req)
	if wUncommitted.Code != http.StatusForbidden {
		t.Fatalf("uncommitted fallback status = %d, want 403", wUncommitted.Code)
	}
}
