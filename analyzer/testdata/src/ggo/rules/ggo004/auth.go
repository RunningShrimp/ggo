package authn

import (
	"context"
	"net/http"

	"github.com/RunningShrimp/ggo/core"
	"github.com/RunningShrimp/ggo/core/httpx"
)

type createReq struct{ Name string }
type createResp struct{ ID string }

func handler(*core.Request, createReq) (createResp, error)        { return createResp{}, nil }
func httpxHandler(context.Context, createReq) (createResp, error) { return createResp{}, nil }

func register(r *core.Router, s *httpx.Server, g *httpx.Group, h http.Handler) {
	core.Get[createReq, createResp](r, "/users", handler) // want `endpoint GET /users has no explicit auth policy option`
	core.Post[createReq, createResp](r, "/users", handler, core.RequirePerm("user:create"))
	core.Delete[createReq, createResp](r, "/users/123", handler, core.RequireAuth())
	core.Raw(r, http.MethodGet, "/users/raw", h, core.Public())
	core.Raw(r, http.MethodGet, "/users/raw-bad", h)                                     // want `endpoint ANY /users/raw-bad has no explicit auth policy option`
	core.Get[createReq, createResp](r, "/users/empty-perm", handler, core.RequirePerm()) // want `empty RequirePerm`
	//ggo:auth-inherited
	core.Get[createReq, createResp](r, "/users/ghost", handler) // want `endpoint GET /users/ghost has no explicit auth policy option`

	httpx.Get[createReq, createResp](s, "/v2/users", httpxHandler) // want `endpoint GET /v2/users has no explicit auth policy option`
	httpx.Post[createReq, createResp](s, "/v2/users", httpxHandler, httpx.RequirePerm("user:create"))
	httpx.Get[createReq, createResp](s, "/v2/empty-perm", httpxHandler, httpx.RequirePerm("")) // want `empty RequirePerm`
	s.Raw(http.MethodGet, "/v2/raw", h, httpx.Public())
	s.Raw(http.MethodGet, "/v2/raw-bad", h)        // want `endpoint ANY /v2/raw-bad has no explicit auth policy option`
	g.Raw(http.MethodPost, "/v2/group-raw-bad", h) // want `endpoint ANY /v2/group-raw-bad has no explicit auth policy option`
	// ggo:allow GGO004 — sanctioned webhook
	s.Raw(http.MethodPost, "/v2/webhook", h)
}
