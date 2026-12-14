// Package authn exercises GGO004 alone: every endpoint registration must
// declare an explicit auth policy.
package authn

import "github.com/RunningShrimp/ggo/core"

type createReq struct{ Name string }
type createResp struct{ ID string }

func handler(*core.Request, createReq) (createResp, error) { return createResp{}, nil }

func register(r *core.Router) {
	core.Get[createReq, createResp](r, "/users", handler) // want `endpoint GET /users has no explicit auth policy option`
	core.Post[createReq, createResp](r, "/users", handler, core.RequirePerm("user:create"))
	core.Delete[createReq, createResp](r, "/users/123", handler, core.RequireAuth())
	core.Raw[createReq, createResp](r, "/users/raw", handler, core.Public())
}
