// R1 四身份五操作权限矩阵（docs/roadmap-phase-5.md R1）。
// 每格使用独立应用：先由 Alice 种一笔待支付订单，再以该格身份访问对应路由。
// 拒绝格复查总笔数仍为 1 且原订单仍为 pending（拒绝无副作用）。
// 匿名走框架 401；登录后权限由端点 RequirePerm 裁决 403；行级所有权在 service 裁决 403。
package main

import (
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

func matrixApp(t *testing.T) (*OrderRepo, *testkit.TestApp) {
	t.Helper()
	repo := NewOrderRepo()
	ta := testkit.NewApp(t, NewOrderModule(NewOrderService(repo)).Routes)
	ta.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
		Do().AssertStatus(201)
	if repo.Len() != 1 {
		t.Fatalf("seed: repo len = %d, want 1", repo.Len())
	}
	return repo, ta
}

type matrixCell struct {
	row   string
	col   string
	anon  bool
	user  string
	perms []string
	want  int
	count int
}

func TestAuthorizationMatrix(t *testing.T) {
	full := []string{"order:create", "order:pay", "order:cancel"}
	cells := []matrixCell{
		// 匿名：五格全 401。
		{row: "anonymous", col: "create", anon: true, want: 401, count: -1},
		{row: "anonymous", col: "list", anon: true, want: 401, count: -1},
		{row: "anonymous", col: "get", anon: true, want: 401, count: -1},
		{row: "anonymous", col: "pay", anon: true, want: 401, count: -1},
		{row: "anonymous", col: "cancel", anon: true, want: 401, count: -1},
		// Alice 已登录，无操作权限：只读本人，写操作 403。
		{row: "alice-no-perm", col: "create", user: "alice", want: 403, count: -1},
		{row: "alice-no-perm", col: "list", user: "alice", want: 200, count: 1},
		{row: "alice-no-perm", col: "get", user: "alice", want: 200, count: -1},
		{row: "alice-no-perm", col: "pay", user: "alice", want: 403, count: -1},
		{row: "alice-no-perm", col: "cancel", user: "alice", want: 403, count: -1},
		// Alice 有操作权限：五格全通。
		{row: "alice-full", col: "create", user: "alice", perms: full, want: 201, count: -1},
		{row: "alice-full", col: "list", user: "alice", perms: full, want: 200, count: 1},
		{row: "alice-full", col: "get", user: "alice", perms: full, want: 200, count: -1},
		{row: "alice-full", col: "pay", user: "alice", perms: full, want: 200, count: -1},
		{row: "alice-full", col: "cancel", user: "alice", perms: full, want: 200, count: -1},
		// Bob 有操作权限但非所有者：可建自己的单，跨主体读写操作全拒。
		{row: "bob-full", col: "create", user: "bob", perms: full, want: 201, count: -1},
		{row: "bob-full", col: "list", user: "bob", perms: full, want: 200, count: 0},
		{row: "bob-full", col: "get", user: "bob", perms: full, want: 403, count: -1},
		{row: "bob-full", col: "pay", user: "bob", perms: full, want: 403, count: -1},
		{row: "bob-full", col: "cancel", user: "bob", perms: full, want: 403, count: -1},
	}
	if len(cells) != 20 {
		t.Fatalf("matrix has %d cells, want 20", len(cells))
	}
	for _, c := range cells {
		t.Run(c.row+"/"+c.col, func(t *testing.T) {
			repo, ta := matrixApp(t)
			switch c.col {
			case "create":
				req := ta.Post("/v1/orders")
				if !c.anon {
					req = req.AsUser(c.user, c.perms...)
				}
				r := req.JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do()
				r.AssertStatus(c.want)
				if c.want == 201 {
					r.AssertJSONPath("status", "pending")
				}
			case "list":
				req := ta.Get("/v1/orders")
				if !c.anon {
					req = req.AsUser(c.user, c.perms...)
				}
				r := req.Do()
				r.AssertStatus(c.want)
				if c.count >= 0 {
					var out ListOrdersResp
					r.Decode(&out)
					if len(out.Items) != c.count {
						t.Fatalf("list items = %d, want %d", len(out.Items), c.count)
					}
				}
			case "get":
				req := ta.Get("/v1/orders/ord-000001")
				if !c.anon {
					req = req.AsUser(c.user, c.perms...)
				}
				r := req.Do()
				r.AssertStatus(c.want)
				if c.want == 200 {
					r.AssertJSONPath("id", "ord-000001")
				}
			case "pay":
				req := ta.Post("/v1/orders/ord-000001/pay")
				if !c.anon {
					req = req.AsUser(c.user, c.perms...)
				}
				r := req.Do()
				r.AssertStatus(c.want)
				if c.want == 200 {
					r.AssertJSONPath("status", "paid")
				}
			case "cancel":
				req := ta.Post("/v1/orders/ord-000001/cancel")
				if !c.anon {
					req = req.AsUser(c.user, c.perms...)
				}
				r := req.Do()
				r.AssertStatus(c.want)
				if c.want == 200 {
					r.AssertJSONPath("status", "cancelled")
				}
			default:
				t.Fatalf("unknown column %q", c.col)
			}
			if c.want != 200 && c.want != 201 {
				if repo.Len() != 1 {
					t.Fatalf("repo len = %d after reject, want 1", repo.Len())
				}
				o, ok := repo.Get("ord-000001")
				if !ok || o.Status != StatusPending {
					t.Fatalf("seed order changed after reject: ok=%v status=%s", ok, o.Status)
				}
			}
		})
	}
}
