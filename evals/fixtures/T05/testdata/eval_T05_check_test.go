package main

import (
	"sync"
	"testing"
)

// TestEvalT05ConcurrentAccess 冻结 T05 行为断言：并发 Save/Get/List/UpdateStatus
// 在 -race 下必须无数据竞态，且终态一致（50 单全部 paid）。
func TestEvalT05ConcurrentAccess(t *testing.T) {
	repo := NewOrderRepo()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := &Order{SKU: "sku-pen", Quantity: 1, AmountYen: 150, Status: StatusPending, OwnerID: "u1", Tenant: "tn"}
			id := repo.Save(o)
			_, _ = repo.Get(id)
			_ = repo.List("u1", false)
			if !repo.UpdateStatus(id, StatusPending, StatusPaid) {
				t.Errorf("update %s should succeed", id)
			}
		}()
	}
	wg.Wait()
	if got := repo.Len(); got != 50 {
		t.Fatalf("len = %d, want 50", got)
	}
	for _, o := range repo.List("u1", false) {
		if o.Status != StatusPaid {
			t.Fatalf("order %s status = %s, want paid", o.ID, o.Status)
		}
	}
}