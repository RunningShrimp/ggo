// replay_test.go — P6-01（D 行为等价回放，docs/roadmap-phase-6.md）。
// 同一组冻结场景在 gGo 应用与合成外部框架样本上逐字回放：状态码、业务码、
// 副作用（订单数与终态）零差异；期望表 testdata/frozen/replay_expectations.json
// 缺失即失败（fail-closed，不得静默放行）。合成样本不代表外部框架验证。
package migration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/examples/migration"
	"github.com/RunningShrimp/ggo/examples/migration/legacy"
	"github.com/RunningShrimp/ggo/testkit"
)

type frozenExpect struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

type frozenStep struct {
	Method  string         `json:"method"`
	Path    string         `json:"path"`
	Subject string         `json:"subject"`
	Perms   []string       `json:"perms"`
	Body    map[string]any `json:"body"`
	Capture string         `json:"capture"`
	Expect  frozenExpect   `json:"expect"`
}

type frozenEffect struct {
	Orders     int    `json:"orders"`
	LastStatus string `json:"last_status"`
}

type frozenScenario struct {
	Name   string       `json:"name"`
	Steps  []frozenStep `json:"steps"`
	Effect frozenEffect `json:"effect"`
}

type frozenDoc struct {
	Meta      map[string]any   `json:"meta"`
	Scenarios []frozenScenario `json:"scenarios"`
}

// effectStore 统一两侧的副作用观测面。
type effectStore interface {
	Len() int
	Status(id string) string
}

func TestReplay(t *testing.T) {
	raw, err := os.ReadFile("testdata/frozen/replay_expectations.json")
	if err != nil {
		t.Fatalf("frozen expectations missing (fail-closed): %v", err)
	}
	var doc frozenDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("frozen expectations invalid: %v", err)
	}
	if len(doc.Scenarios) < 6 {
		t.Fatalf("frozen expectations must cover at least 6 scenarios, got %d", len(doc.Scenarios))
	}

	for _, side := range []string{"ggo", "legacy"} {
		for _, sc := range doc.Scenarios {
			t.Run(side+"/"+sc.Name, func(t *testing.T) {
				var h http.Handler
				var eff effectStore
				switch side {
				case "ggo":
					st := migration.NewOrderStore()
					app := testkit.NewApp(t, migration.NewModule(st).Routes)
					h, eff = app.Server, st
				case "legacy":
					st := legacy.NewStore()
					h, eff = legacy.Handler(st), st
				default:
					t.Fatalf("unknown side %q", side)
				}

				captured := ""
				for i, step := range sc.Steps {
					path := strings.ReplaceAll(step.Path, "{id}", captured)
					var body bytes.Buffer
					if step.Body != nil {
						_ = json.NewEncoder(&body).Encode(step.Body)
					}
					req := httptest.NewRequest(step.Method, path, &body)
					if step.Body != nil {
						req.Header.Set("Content-Type", "application/json")
					}
					if step.Subject != "" {
						req.Header.Set("X-GGo-Test-Subject", step.Subject)
					}
					if len(step.Perms) > 0 {
						req.Header.Set("X-GGo-Test-Perms", strings.Join(step.Perms, ","))
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)

					if rec.Code != step.Expect.Status {
						t.Fatalf("step %d (%s %s): status = %d, want %d (body: %s)",
							i, step.Method, path, rec.Code, step.Expect.Status, rec.Body.String())
					}
					if got := responseCode(rec.Body.Bytes()); got != step.Expect.Code {
						t.Fatalf("step %d (%s %s): code = %q, want %q (body: %s)",
							i, step.Method, path, got, step.Expect.Code, rec.Body.String())
					}
					if step.Capture != "" {
						captured = captureField(rec.Body.Bytes(), step.Capture)
						if captured == "" {
							t.Fatalf("step %d: could not capture %q from body: %s", i, step.Capture, rec.Body.String())
						}
					}
				}

				if eff.Len() != sc.Effect.Orders {
					t.Fatalf("effect: orders = %d, want %d", eff.Len(), sc.Effect.Orders)
				}
				if captured != "" && eff.Status(captured) != sc.Effect.LastStatus {
					t.Fatalf("effect: order %s status = %q, want %q", captured, eff.Status(captured), sc.Effect.LastStatus)
				}
			})
		}
	}
}

// responseCode 归一化冻结的业务码：错误信封取 error.code，成功信封取顶层 code。
func responseCode(body []byte) string {
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		return ""
	}
	if e, ok := top["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		return code
	}
	switch c := top["code"].(type) {
	case string:
		return c
	case float64:
		return fmt.Sprintf("%.0f", c)
	}
	return ""
}

// captureField 从成功响应取字段：裸数据对象（顶层）优先，其次信封 data。
func captureField(body []byte, field string) string {
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		return ""
	}
	if v, ok := top[field].(string); ok && v != "" {
		return v
	}
	data, _ := top["data"].(map[string]any)
	if data == nil {
		return ""
	}
	v, _ := data[field].(string)
	return v
}

// TestMigrationOrderStoreNoDataRace 验证 OrderStore/legacy.Store 并发 Get + Cancel 零竞态。
func TestMigrationOrderStoreNoDataRace(t *testing.T) {
	t.Run("ggo", func(t *testing.T) {
		st := migration.NewOrderStore()
		for range 100 {
			o := st.Create("alice", "sku-1", 1)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				if got, ok := st.Get(o.ID); ok {
					_ = got.Status
				}
			}()
			go func() {
				defer wg.Done()
				st.Cancel(o.ID)
			}()
			wg.Wait()
		}
	})

	t.Run("legacy", func(t *testing.T) {
		st := legacy.NewStore()
		for range 100 {
			o := st.Create("alice", "sku-1", 1)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				if got, ok := st.Get(o.ID); ok {
					_ = got.Status
				}
			}()
			go func() {
				defer wg.Done()
				st.Cancel(o.ID)
			}()
			wg.Wait()
		}
	})
}
