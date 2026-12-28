package ctxchain

import (
	stdctx "context"
	"net/http"

	"github.com/RunningShrimp/ggo/core/httpx"
)

func handle(ctx stdctx.Context) {
	_ = stdctx.Background() // want `context.Background breaks the context chain inside handle`
	_ = ctx
}

// ggo:allow GGO005 — deliberate async detachment
func handleDetached(ctx stdctx.Context) {
	_ = stdctx.TODO()
	_ = ctx
}

func handleHTTP(r *http.Request) {
	_ = stdctx.Background() // want `context.Background breaks the context chain inside handleHTTP`
	_ = r
}

func handleHttpxCtx(c *httpx.Context) {
	_ = stdctx.Background() // want `context.Background breaks the context chain inside handleHttpxCtx`
	_ = c
}

func registerClosure() func(stdctx.Context) {
	return func(ctx stdctx.Context) {
		_ = stdctx.Background() // want `context.Background breaks the context chain`
		_ = ctx
	}
}

func TestHelper(ctx stdctx.Context) {
	_ = stdctx.Background() // want `context.Background breaks the context chain inside TestHelper`
	_ = ctx
}
