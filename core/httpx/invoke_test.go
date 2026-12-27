package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestSPIMiddlewareCrossTransportParity(t *testing.T) {
	if _, err := httpx.New(httpx.WithInvokerMiddleware(nil)); err == nil {
		t.Fatal("nil middleware accepted")
	}
	var order string
	mw := func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
			if m.Transport != "http" || m.Metadata[":method"] != "GET" || m.Metadata[":path"] == "" || m.HasPrincipal || m.Metadata["x-test"] != "ok" || m.TraceParent != "parent" || m.IdempotencyKey != "id" {
				t.Errorf("meta %+v", m)
			}
			order += "a"
			defer func() { order += "z" }()
			if m.Operation == "/raw/{id}" {
				if _, ok := in.(*http.Request); !ok {
					t.Error("wrong Raw request")
				}
				return nil, contract.NewError(contract.KindForbidden, "", "denied")
			}
			if m.Operation != "/typed/{id}" {
				t.Error(m.Operation)
			}
			return next(ctx, m, in)
		}
	}
	s, err := httpx.New(httpx.WithInvokerMiddleware(mw))
	if err != nil {
		t.Fatal(err)
	}
	type Input struct {
		ID string `path:"id"`
	}
	httpx.Get(s, "/typed/{id}", func(ctx context.Context, in Input) (httpx.Empty, error) { order += in.ID; return httpx.Empty{}, nil }, httpx.Public())
	s.Raw("GET", "/raw/{id}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("bypassed") }), httpx.Public())
	if err = s.Build(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{{"typed", 204, "a42z"}, {"raw", 403, "az"}} {
		t.Run(tc.name, func(t *testing.T) {
			order = ""
			r := httptest.NewRequest("GET", "/"+tc.name+"/42", nil)
			r.Header.Set("Idempotency-Key", "id")
			r.Header.Set("Traceparent", "parent")
			r.Header.Set("X-Test", "ok")
			r.Header.Set(":method", "PUT")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != tc.status || order != tc.want {
				t.Fatalf("%d %s %s", w.Code, order, w.Body.String())
			}
		})
	}
}
