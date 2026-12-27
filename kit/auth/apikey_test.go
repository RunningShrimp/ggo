package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
