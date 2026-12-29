package grpc

import "context"

type Server struct{}
type MethodDesc struct {
	MethodName string
	Handler    any
}
type StreamDesc struct {
	StreamName string
	Handler    any
}
type ServiceDesc struct {
	ServiceName string
	HandlerType any
	Methods     []MethodDesc
	Streams     []StreamDesc
}
type CallOption interface{}

func (*Server) RegisterService(*ServiceDesc, any)                  {}
func (*ClientConn) Invoke(context.Context, string, any, any) error { return nil }
func (*ClientConn) NewStream(context.Context, string) error        { return nil }
