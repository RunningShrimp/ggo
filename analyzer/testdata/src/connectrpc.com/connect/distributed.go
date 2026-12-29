package connect

import "context"

type Request[T any] struct{}
type Response[T any] struct{}
type Client[T, U any] struct{}
type ClientStreamForClient[T, U any] struct{}
type BidiStreamForClient[T, U any] struct{}

func (*Client[T, U]) CallUnary(context.Context, *Request[T]) (*Response[U], error) { return nil, nil }
func (*ClientStreamForClient[T, U]) Send(*T) error                                 { return nil }
func (*BidiStreamForClient[T, U]) Receive() (*U, error)                            { return nil, nil }
