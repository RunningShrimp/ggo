// R2 订单状态不变量（docs/roadmap-phase-5.md R2）。
// TestOrderTransitions：六种迁移全表——pending 出发两格成功，paid/cancelled 出发四格 409 且终态保持。
// TestOrderCompetingWrites：同一订单的支付与取消在同一个起跑信号下并发 100 轮，
// 每轮恰一个 200、一个 409（ORDER_STATE_INVALID），持久终态与成功者一致。
package main

import (
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

var statePerms = []string{"order:create", "order:pay", "order:cancel"}

// stateApp 建独立应用，Alice 创建一笔订单并按 initial 驱动到目标初态，返回应用与订单 ID。
func stateApp(t *testing.T, initial string) (*testkit.TestApp, string) {
	t.Helper()
	repo := NewOrderRepo()
	ta := testkit.NewApp(t, NewOrderModule(NewOrderService(repo)).Routes)
	var created CreateOrderResp
	ta.Post("/v1/orders").AsUser("alice", statePerms...).
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
		Do().AssertStatus(201).Decode(&created)
	switch initial {
	case StatusPending:
	case StatusPaid:
		ta.Post("/v1/orders/"+created.ID+"/pay").AsUser("alice", statePerms...).
			Do().AssertStatus(200)
	case StatusCancelled:
		ta.Post("/v1/orders/"+created.ID+"/cancel").AsUser("alice", statePerms...).
			Do().AssertStatus(200)
	default:
		t.Fatalf("unknown initial state %q", initial)
	}
	return ta, created.ID
}

func TestOrderTransitions(t *testing.T) {
	cells := []struct {
		initial string
		action  string
		want    int
		final   string
	}{
		{initial: StatusPending, action: "pay", want: 200, final: StatusPaid},
		{initial: StatusPending, action: "cancel", want: 200, final: StatusCancelled},
		{initial: StatusPaid, action: "pay", want: 409, final: StatusPaid},
		{initial: StatusPaid, action: "cancel", want: 409, final: StatusPaid},
		{initial: StatusCancelled, action: "pay", want: 409, final: StatusCancelled},
		{initial: StatusCancelled, action: "cancel", want: 409, final: StatusCancelled},
	}
	if len(cells) != 6 {
		t.Fatalf("transition table has %d cells, want 6", len(cells))
	}
	for _, c := range cells {
		t.Run(c.initial+"/"+c.action, func(t *testing.T) {
			ta, id := stateApp(t, c.initial)
			r := ta.Post("/v1/orders/"+id+"/"+c.action).AsUser("alice", statePerms...).Do()
			r.AssertStatus(c.want)
			if c.want == 200 {
				r.AssertJSONPath("status", c.final)
			} else {
				r.AssertErrorCode(CodeOrderState)
			}
			var out GetOrderResp
			ta.Get("/v1/orders/"+id).AsUser("alice", statePerms...).Do().
				AssertStatus(200).Decode(&out)
			if out.Status != c.final {
				t.Fatalf("final status = %s, want %s", out.Status, c.final)
			}
		})
	}
}

func TestOrderCompetingWrites(t *testing.T) {
	repo := NewOrderRepo()
	ta := testkit.NewApp(t, NewOrderModule(NewOrderService(repo)).Routes)
	const rounds = 100
	for i := 1; i <= rounds; i++ {
		var created CreateOrderResp
		ta.Post("/v1/orders").AsUser("alice", statePerms...).
			JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
			Do().AssertStatus(201).Decode(&created)
		id := created.ID
		start := make(chan struct{})
		type outcome struct {
			action string
			status int
			body   string
		}
		done := make(chan outcome, 2)
		runner := func(action string) {
			<-start
			r := ta.Post("/v1/orders/"+id+"/"+action).AsUser("alice", statePerms...).Do()
			done <- outcome{action: action, status: r.Status(), body: string(r.Body())}
		}
		go runner("pay")
		go runner("cancel")
		close(start)
		a, b := <-done, <-done
		if !((a.status == 200 && b.status == 409) || (a.status == 409 && b.status == 200)) {
			t.Fatalf("round %d order %s: statuses %s=%d %s=%d, want exactly one 200 and one 409",
				i, id, a.action, a.status, b.action, b.status)
		}
		var winner, loser outcome
		if a.status == 200 {
			winner, loser = a, b
		} else {
			winner, loser = b, a
		}
		if !strings.Contains(loser.body, CodeOrderState) {
			t.Fatalf("round %d order %s: loser body missing %s: %s",
				i, id, CodeOrderState, loser.body)
		}
		wantFinal := StatusCancelled
		if winner.action == "pay" {
			wantFinal = StatusPaid
		}
		o, ok := repo.Get(id)
		if !ok || o.Status != wantFinal {
			t.Fatalf("round %d order %s: persisted status %v (ok=%v), want %s matching winner %s",
				i, id, o.Status, ok, wantFinal, winner.action)
		}
	}
	if repo.Len() != rounds {
		t.Fatalf("repo len = %d, want %d", repo.Len(), rounds)
	}
}
