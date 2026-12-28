package runtimemcp

import (
	"reflect"
	"testing"

	"github.com/RunningShrimp/ggo/core/httpx"
)

type customStrings []string

func TestCompileInputListFlagMatchesExactStringSlice(t *testing.T) {
	type req struct {
		Exact []string      `query:"exact"`
		Named customStrings `query:"named"`
		Ints  []int         `query:"ints"`
	}
	ep := httpx.EndpointMeta{
		ReqType: reflect.TypeFor[req](),
		Fields: []httpx.FieldMeta{
			{Name: "exact", Source: "query"},
			{Name: "named", Source: "query"},
			{Name: "ints", Source: "query"},
		},
	}
	plan, _, err := compileInput(ep)
	if err != nil {
		t.Fatal(err)
	}
	if !plan["exact"].list {
		t.Fatal("expected exact []string query field to have list=true")
	}
	if plan["named"].list {
		t.Fatal("expected named []string query field to have list=false")
	}
	if plan["ints"].list {
		t.Fatal("expected []int query field to have list=false")
	}
}
