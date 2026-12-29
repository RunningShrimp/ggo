package host

import "context"

type Host struct{}

type Transport interface {
	Serve(context.Context) error
	Drain(context.Context) error
}
