package authn

import (
	"context"
	"net/http"

	"github.com/RunningShrimp/ggo/core/httpx"
)

type createReq struct{ Name string }
type createResp struct{ ID string }

func httpxHandler(context.Context, createReq) (createResp, error) { return createResp{}, nil }

func register(s *httpx.Server, g *httpx.Group, h http.Handler) {
	httpx.Get[createReq, createResp](s, "/v2/users", httpxHandler) // want `endpoint GET /v2/users has no explicit auth policy option`
	httpx.Post[createReq, createResp](s, "/v2/users", httpxHandler, httpx.RequirePerm("user:create"))
	httpx.Get[createReq, createResp](s, "/v2/empty-perm", httpxHandler, httpx.RequirePerm("")) // want `empty RequirePerm`
	httpx.Get[createReq, createResp](s, "/v2/no-perm", httpxHandler, httpx.RequirePerm("   ")) // want `empty RequirePerm`
	httpx.Delete[createReq, createResp](s, "/v2/users/123", httpxHandler, httpx.RequireAuth())
	//ggo:auth-inherited
	httpx.Get[createReq, createResp](s, "/v2/ghost", httpxHandler) // want `endpoint GET /v2/ghost has no explicit auth policy option`
	s.Raw(http.MethodGet, "/v2/raw", h, httpx.Public())
	s.Raw(http.MethodGet, "/v2/raw-bad", h)        // want `endpoint ANY /v2/raw-bad has no explicit auth policy option`
	g.Raw(http.MethodPost, "/v2/group-raw-bad", h) // want `endpoint ANY /v2/group-raw-bad has no explicit auth policy option`
	// ggo:allow GGO004 — sanctioned webhook
	s.Raw(http.MethodPost, "/v2/webhook", h)
	const emptyPerm = ""
	httpx.Get[createReq, createResp](s, "/v2/const-empty", httpxHandler, httpx.RequirePerm(emptyPerm)) // want `empty RequirePerm`
	httpx.Get[createReq, createResp](s, "/v2/mixed-empty", httpxHandler, httpx.RequirePerm("ok", ""))  // want `empty RequirePerm`
	s.Mount("/v2/mount-bad", h)                                                                        // want `endpoint MOUNT /v2/mount-bad has no explicit auth policy option`
	s.Mount("/v2/mount-ok", h, httpx.Public())
	mount := s.Mount
	mount("/v2/mount-var-bad", h) // want `endpoint MOUNT /v2/mount-var-bad has no explicit auth policy option`
	opts := []httpx.EndpointOption{httpx.Public()}
	opts = append(opts, httpx.RequireAuth())
	s.Mount("/v2/mount-slice-ok", h, opts...)
	badOpts := []httpx.EndpointOption{httpx.Public()}
	if h != nil {
		badOpts = nil
	}
	s.Mount("/v2/mount-slice-overwrite", h, badOpts...) // want `endpoint MOUNT /v2/mount-slice-overwrite has no explicit auth policy option`
	idxOpts := []httpx.EndpointOption{httpx.Public()}
	idxOpts[0] = nil
	s.Mount("/v2/mount-slice-index", h, idxOpts...) // want `endpoint MOUNT /v2/mount-slice-index has no explicit auth policy option`
	clrOpts := []httpx.EndpointOption{httpx.Public()}
	clear(clrOpts)
	s.Mount("/v2/mount-slice-clear", h, clrOpts...) // want `endpoint MOUNT /v2/mount-slice-clear has no explicit auth policy option`
	dynPerm := "user:read"
	httpx.Get[createReq, createResp](s, "/v2/dyn-perm", httpxHandler, httpx.RequirePerm(dynPerm)) // want `empty RequirePerm`
}
