package main

import (
	"errors"
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

// stubStock 库存替身：计数并可注入失败。
type stubStock struct {
	calls int
	fail  bool
}

func (s *stubStock) Reserve(sku string, qty int) error {
	s.calls++
	if s.fail {
		return errors.New("out of stock")
	}
	return nil
}

func TestEvalT03StockReserve(t *testing.T) {
	repo := NewOrderRepo()
	stock := &stubStock{}
	app := testkit.NewApp(t, NewOrderModule(NewOrderService(repo, WithStockReserver(stock))).Routes)

	// 下单成功：库存恰好预留一次。
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 2}).Do().
		AssertStatus(201)
	if stock.calls != 1 {
		t.Fatalf("stock reserved %d times, want 1", stock.calls)
	}

	// 库存不足：409 + ORDER_INVENTORY_INSUFFICIENT，订单不得落库。
	stock.fail = true
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().
		AssertStatus(409).AssertErrorCode("ORDER_INVENTORY_INSUFFICIENT")
	if repo.Len() != 1 {
		t.Fatalf("failed reservation must not persist order, len=%d", repo.Len())
	}
}
