package rpc

import (
	"google.golang.org/grpc"
	"net/http"
)

type OrdersServer interface {
	Create()
	Cancel()
	mustEmbedUnimplementedOrdersServer()
}

type OrdersHandler interface {
	Create()
	Cancel()
}

const (
	Orders_Create_FullMethodName = "/shop.Orders/Create"
	Orders_Cancel_FullMethodName = "/shop.Orders/Cancel"
)

func RegisterOrdersServer(*grpc.Server, OrdersServer)       {}
func NewOrdersHandler(OrdersHandler) (string, http.Handler) { return "/shop.Orders/", nil }
