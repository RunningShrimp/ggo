package rpc

import "google.golang.org/grpc"

type OrdersServer interface {
	Create()
	Cancel()
	mustEmbedUnimplementedOrdersServer()
}

const (
	Orders_Create_FullMethodName = "/shop.Orders/Create"
	Orders_Cancel_FullMethodName = "/shop.Orders/Cancel"
)

func RegisterOrdersServer(*grpc.Server, OrdersServer) {}
