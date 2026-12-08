// Package ctxchain exercises GGO005 alone: context.Background inside a
// request handler breaks the context chain unless detached.
package ctxchain

import "context"

func handle(ctx context.Context) {
	_ = context.Background() // want `context.Background breaks the context chain inside handle`
	_ = ctx
}

//ggo:detach
func handleDetached(ctx context.Context) {
	_ = context.TODO()
	_ = ctx
}

func handleChained(ctx context.Context) {
	_ = ctx
}
