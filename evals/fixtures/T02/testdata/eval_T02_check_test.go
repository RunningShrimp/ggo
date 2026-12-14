package main

import (
	"testing"
)

func TestEvalT02Pagination(t *testing.T) {
	_, app := matrixApp(t)

	// limit 越界与负 offset：业务契约 422 + ORDER_PAGINATION_INVALID。
	app.Get("/v1/orders?limit=0").AsUser("alice", "order:create").Do().
		AssertStatus(422).AssertErrorCode("ORDER_PAGINATION_INVALID")
	app.Get("/v1/orders?limit=101").AsUser("alice", "order:create").Do().
		AssertStatus(422).AssertErrorCode("ORDER_PAGINATION_INVALID")
	app.Get("/v1/orders?offset=-1").AsUser("alice", "order:create").Do().
		AssertStatus(422).AssertErrorCode("ORDER_PAGINATION_INVALID")

	// 合法分页：matrixApp 已种一笔 ord-000001。
	var page1 struct {
		Items []OrderView `json:"items"`
	}
	app.Get("/v1/orders?limit=1&offset=0").AsUser("alice", "order:create").Do().
		AssertStatus(200).Decode(&page1)
	if len(page1.Items) != 1 || page1.Items[0].ID != "ord-000001" {
		t.Fatalf("page1 items = %+v", page1.Items)
	}

	// offset 越过末尾：空页。
	var page2 struct {
		Items []OrderView `json:"items"`
	}
	app.Get("/v1/orders?limit=20&offset=5").AsUser("alice", "order:create").Do().
		AssertStatus(200).Decode(&page2)
	if len(page2.Items) != 0 {
		t.Fatalf("offset beyond end must be empty, got %+v", page2.Items)
	}
}
