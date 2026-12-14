package impactmod

import "testing"

func TestRoutes(t *testing.T) {
	var r Router
	RegisterRoutes(&r, &Service{})
}

func TestListOrders(t *testing.T) {
	if got := (&Service{}).listOrders(); len(got) != 0 {
		t.Fatalf("listOrders returned %v, want empty", got)
	}
}

func TestCreateOrder(t *testing.T) {
	req := OrderReq{SKU: "sku-book", Qty: 2}
	view := (&Service{}).createOrder(req)
	if view.SKU != "sku-book" {
		t.Fatalf("SKU %q, want sku-book", view.SKU)
	}
}

func TestGetOrder(t *testing.T) {
	view := (&Service{}).getOrder("alice", "alice")
	if view.SKU != "ord-1" {
		t.Fatalf("get order: %q", view.SKU)
	}
}

func TestPayOrder(t *testing.T) {
	if code := (&Service{}).payOrder("alice", "alice"); code != "paid" {
		t.Fatalf("pay order: %q", code)
	}
}

func TestCancelOrder(t *testing.T) {
	if code := (&Service{}).cancelOrder("alice", "bob"); code != "forbidden" {
		t.Fatalf("cancel order: %q", code)
	}
}

func TestDynamic(t *testing.T) {
	if dynamicHandler() != "dynamic" {
		t.Fatalf("dynamic handler changed")
	}
}

func TestRefundDispatch(t *testing.T) {
	var r Refunder = &ledger{}
	if got := r.Refund("ord-1"); got != "refund:ord-1" {
		t.Fatalf("refund: %q", got)
	}
	if got := (&Service{}).RefundDispatch(r, "ord-2"); got != "refund:ord-2" {
		t.Fatalf("refund dispatch: %q", got)
	}
}
