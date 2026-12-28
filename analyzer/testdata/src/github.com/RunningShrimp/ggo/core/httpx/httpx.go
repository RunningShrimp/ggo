package httpx

import (
	"context"
	"net/http"
)

type Context struct{}
type Router interface{ raw() }
type Server struct{}
type Group struct{}
type EndpointOption func(*http.Request)

func (*Server) raw() {}
func (*Group) raw()  {}

func (s *Server) Raw(method, pattern string, h http.Handler, opts ...EndpointOption) {}
func (s *Server) Mount(pattern string, h http.Handler, opts ...EndpointOption)       {}
func (g *Group) Raw(method, pattern string, h http.Handler, opts ...EndpointOption)  {}

func Public() EndpointOption                 { return func(*http.Request) {} }
func RequireAuth() EndpointOption            { return func(*http.Request) {} }
func RequirePerm(p ...string) EndpointOption { return func(*http.Request) {} }

func Get[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
}
func Post[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
}
func Put[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
}
func Patch[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
}
func Delete[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
}
