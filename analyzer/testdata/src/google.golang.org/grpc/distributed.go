package grpc

import "context"

type Server struct{}
type CallOption interface{}

func (*ClientConn) Invoke(context.Context, string, any, any) error { return nil }
func (*ClientConn) NewStream(context.Context, string) error        { return nil }
