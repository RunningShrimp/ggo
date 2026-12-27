package openapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/RunningShrimp/ggo/contrib/openapi"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestOpenAPISPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		s, err := httpx.New()
		if err != nil {
			t.Fatal(err)
		}
		httpx.Get(s, "/example", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public())
		if err = s.Build(); err != nil {
			t.Fatal(err)
		}
		h, err := openapi.NewHandler(openapi.WithServer(s))
		if err != nil {
			t.Fatal(err)
		}
		c, err := host.NewFuncComponent(host.WithFuncName("openapi"), host.WithHealth(func(ctx context.Context) error {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/docs/openapi.json", nil))
			var doc struct {
				Paths map[string]map[string]json.RawMessage
			}
			if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				return err
			}
			if w.Code != 200 || len(doc.Paths["/example"]["get"]) == 0 {
				return fmt.Errorf("unexpected OpenAPI response %d: %s", w.Code, w.Body)
			}
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return c
	})
}
