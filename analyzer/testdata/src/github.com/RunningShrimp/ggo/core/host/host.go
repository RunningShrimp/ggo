package host

import "context"

type Transport interface {
	Serve(context.Context) error
	Drain(context.Context) error
}
