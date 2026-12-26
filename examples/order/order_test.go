// 订单垂直切片测试（docs/roadmap.md Phase 1 DoD：单元 + 权限边界 + 并发竞态）。
// HTTP 层测试统一走 testkit（docs/design/03 §1.1）；业务状态机另做纯单元测试。
package main

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/testkit"
)

func newOrderApp(t *testing.T) *testkit.TestApp {
	t.Helper()
	repo := NewOrderRepo()
	return testkit.NewApp(t, NewOrderModule(NewOrderService(repo)).Routes)
}

// --- 权限边界（GGO004：每个端点都有显式 auth policy） ---

func TestOrderTenantBoundary(t *testing.T) {
	for _, role := range []string{"owner", "admin"} {
		t.Run(role, func(t *testing.T) {
			ta := newOrderApp(t)
			ta.Post("/v1/orders").Header(testkit.TestTenantHeader, "A").AsUser("alice", "order:create").
				JSON(CreateOrderReq{SKU: "sku-book", Quantity: 1}).Do().AssertStatus(201)
			user, perms := "alice", []string{"order:pay", "order:cancel"}
			if role == "admin" {
				user, perms = "bob", append(perms, PermAdmin)
			}
			const path = "/v1/orders/ord-000001"
			for _, tenant := range []string{"B", ""} {
				var list ListOrdersResp
				ta.Get("/v1/orders").Header(testkit.TestTenantHeader, tenant).AsUser(user, perms...).
					Do().AssertStatus(200).Decode(&list)
				if len(list.Items) != 0 {
					t.Errorf("tenant %q saw orders %v", tenant, list.Items)
				}
				for _, req := range []*testkit.RequestBuilder{ta.Get(path), ta.Post(path + "/pay"), ta.Post(path + "/cancel")} {
					req.Header(testkit.TestTenantHeader, tenant).AsUser(user, perms...).
						Do().AssertStatus(403).AssertErrorCode(CodeOrderOwnership)
				}
			}
			ta.Get(path).Header(testkit.TestTenantHeader, "A").AsUser(user, perms...).
				Do().AssertStatus(200).AssertJSONPath("status", StatusPending)
			ta.Post(path+"/pay").Header(testkit.TestTenantHeader, "A").AsUser(user, perms...).
				Do().AssertStatus(200).AssertJSONPath("status", StatusPaid)
		})
	}
}

func TestCreateOrderPermissionBoundary(t *testing.T) {
	ta := newOrderApp(t)

	// 匿名 → 401（框架层鉴权拦截，未到业务代码）。
	ta.Post("/v1/orders").JSON(map[string]any{"sku": "sku-pen", "quantity": 2}).
		Do().AssertStatus(401)

	// 登录但缺 order:create 权限 → 403。
	ta.Post("/v1/orders").AsUser("alice").JSON(map[string]any{"sku": "sku-pen", "quantity": 2}).
		Do().AssertStatus(403)

	// 具备权限 → 201 + 响应体。
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-pen", "quantity": 2}).
		Do().
		AssertStatus(201).
		AssertJSONPath("id", "ord-000001").
		AssertJSONPath("amount_yen", 300).
		AssertJSONPath("status", "pending")
}

func TestGetOrderOwnershipBoundary(t *testing.T) {
	ta := newOrderApp(t)
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)

	// 本人可读。
	ta.Get("/v1/orders/ord-000001").AsUser("alice").Do().
		AssertStatus(200).AssertJSONPath("sku", "sku-book")

	// 他人可登录但不可读 → 403 + 业务错误码。
	ta.Get("/v1/orders/ord-000001").AsUser("mallory").Do().
		AssertStatus(403).AssertErrorCode("ORDER_NOT_OWNED")

	// order:admin 可跨主体读。
	ta.Get("/v1/orders/ord-000001").AsUser("root", "order:admin").Do().
		AssertStatus(200)

	// 不存在的订单 → 404 + 业务错误码。
	ta.Get("/v1/orders/ord-999999").AsUser("alice").Do().
		AssertStatus(404).AssertErrorCode("ORDER_NOT_FOUND")
}

func TestPayCancelStateMachine(t *testing.T) {
	ta := newOrderApp(t)
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)

	// 缺 order:pay → 403。
	ta.Post("/v1/orders/ord-000001/pay").AsUser("alice").Do().AssertStatus(403)

	// 正常支付。
	ta.Post("/v1/orders/ord-000001/pay").AsUser("alice", "order:pay").Do().
		AssertStatus(200).AssertJSONPath("status", "paid")

	// 已支付再支付 → 409。
	ta.Post("/v1/orders/ord-000001/pay").AsUser("alice", "order:pay").Do().
		AssertStatus(409).AssertErrorCode("ORDER_STATE_INVALID")

	// 已支付不可取消 → 409。
	ta.Post("/v1/orders/ord-000001/cancel").AsUser("alice", "order:cancel").Do().
		AssertStatus(409).AssertErrorCode("ORDER_STATE_INVALID")
}

func TestListOrdersFilter(t *testing.T) {
	ta := newOrderApp(t)
	for range 3 {
		ta.Post("/v1/orders").AsUser("alice", "order:create").
			JSON(map[string]any{"sku": "sku-pen", "quantity": 1}).Do().AssertStatus(201)
	}
	ta.Post("/v1/orders/ord-000001/pay").AsUser("alice", "order:pay").Do().AssertStatus(200)

	// 过滤 paid：只应含 ord-000001。
	var paid ListOrdersResp
	ta.Get("/v1/orders?status=paid").AsUser("alice").Do().
		AssertStatus(200).Decode(&paid)
	if len(paid.Items) != 1 || paid.Items[0].ID != "ord-000001" {
		t.Fatalf("paid filter: got %+v want exactly ord-000001", paid.Items)
	}

	// 非法过滤值 → 422（oneof 校验）。
	ta.Get("/v1/orders?status=bogus").AsUser("alice").Do().AssertStatus(422)

	// 默认 all：3 单。
	var all ListOrdersResp
	ta.Get("/v1/orders").AsUser("alice").Do().
		AssertStatus(200).Decode(&all)
	if len(all.Items) != 3 {
		t.Fatalf("all filter: got %d items want 3", len(all.Items))
	}
}

func TestCreateOrderValidation(t *testing.T) {
	ta := newOrderApp(t)
	// quantity=0 违反 required（JSON required = 零值裁决）。
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-pen", "quantity": 0}).Do().AssertStatus(422)
	// quantity 超上限。
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-pen", "quantity": 1001}).Do().AssertStatus(422)
	// 未知 SKU → 业务 400。
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-ufo", "quantity": 1}).Do().
		AssertStatus(400).AssertErrorCode("ORDER_UNKNOWN_SKU")
}

// --- 并发竞态（-race 下验证仓储锁纪律） ---

func TestOrderRepoSnapshots(t *testing.T) {
	repo := NewOrderRepo()
	input := &Order{OwnerID: "alice", Status: StatusPending}
	id := repo.Save(input)
	detail, ok := repo.Get(id)
	list := repo.List("alice", false)
	if !ok || len(list) != 1 || !repo.UpdateStatus(id, StatusPending, StatusPaid) {
		t.Fatal("could not save, read and pay the order")
	}
	if input.Status != StatusPending || detail.Status != StatusPending || list[0].Status != StatusPending {
		t.Error("payment changed the input or a previously returned snapshot")
	}
	input.Status, detail.Status, list[0].Status = StatusCancelled, StatusCancelled, StatusCancelled
	if got, _ := repo.Get(id); got.Status != StatusPaid {
		t.Errorf("caller changed stored status to %q", got.Status)
	}
}

func TestConcurrentCreateAndPay(t *testing.T) {
	ta := newOrderApp(t)
	const workers = 32

	var wg sync.WaitGroup
	ids := make([]string, workers)
	for i := range workers {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			body := `{"sku":"sku-laptop","quantity":1}`
			resp := ta.Post("/v1/orders").
				Header("X-GGo-Test-Subject", fmt.Sprintf("user-%d", n)).
				Header("X-GGo-Test-Perms", "order:create").
				Header("Content-Type", "application/json").
				Raw([]byte(body)).Do()
			resp.AssertStatus(201)
			var out CreateOrderResp // Decode 自动解包信封 data 字段
			resp.Decode(&out)
			ids[n] = out.ID
		}(i)
	}
	wg.Wait()

	// 并发支付各自的订单：全部成功，无状态竞态。
	var wg2 sync.WaitGroup
	for i := range workers {
		wg2.Add(1)
		go func(n int) {
			defer wg2.Done()
			ta.Post("/v1/orders/"+ids[n]+"/pay").
				Header("X-GGo-Test-Subject", fmt.Sprintf("user-%d", n)).
				Header("X-GGo-Test-Perms", "order:pay").Do().AssertStatus(200)
		}(i)
	}
	wg2.Wait()
}

// --- 业务状态机单元测试（不经 HTTP） ---

func TestServiceStateTransitionUnit(t *testing.T) {
	repo := NewOrderRepo()
	svc := NewOrderService(repo)
	p := contract.Principal{Subject: "alice"}

	resp, err := svc.Create(p, &CreateOrderReq{SKU: "sku-pen", Quantity: 3})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if resp.AmountYen != 450 {
		t.Fatalf("amount = %d, want 450", resp.AmountYen)
	}

	if _, err := svc.Pay(p, &OrderActionReq{ID: resp.ID}); err != nil {
		t.Fatalf("pay: %v", err)
	}
	var ce *contract.Error
	if _, err := svc.Cancel(p, &OrderActionReq{ID: resp.ID}); err == nil {
		t.Fatal("cancel after pay must fail")
	} else if !errors.As(err, &ce) || ce.Code() != CodeOrderState {
		t.Fatalf("want %s, got %v", CodeOrderState, err)
	}

	// 未知 SKU。
	if _, err := svc.Create(p, &CreateOrderReq{SKU: "nope", Quantity: 1}); err == nil {
		t.Fatal("unknown sku must fail")
	}
}
