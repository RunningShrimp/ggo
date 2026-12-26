package core

import "net/http"

// Context is a minimal context stub.
type Context struct{}

// Request is a minimal request envelope for the stub.
type Request struct{ ID string }

// Router is a stub router.
type Router struct{}

// EndpointOption is a stub registration option.
type EndpointOption func(*http.Request)

// Handler is the generic endpoint signature.
type Handler[Req, Resp any] func(*Request, Req) (Resp, error)

func Public() EndpointOption                    { return func(*http.Request) {} }
func RequireAuth() EndpointOption               { return func(*http.Request) {} }
func RequirePerm(perm ...string) EndpointOption { return func(*http.Request) {} }

func Get[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
}
func Post[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
}
func Put[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
}
func Patch[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
}
func Delete[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
}
func Raw(r *Router, method, pattern string, h http.Handler, opts ...EndpointOption) {
}
