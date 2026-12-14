package impactmod

// Router is a stand-in for core.Router in this fixture module.
type Router struct{}

// Get registers a GET endpoint.
func (r *Router) Get(pattern string, h any, opts ...any) {}

// Post registers a POST endpoint.
func (r *Router) Post(pattern string, h any, opts ...any) {}

// Raw registers a raw endpoint with an explicit method.
func (r *Router) Raw(method, pattern string, h any, opts ...any) {}

// RequirePerm is a stand-in for the core auth option.
func RequirePerm(perm string) string {
	return perm
}

// RegisterRoutes wires the demo endpoints onto r.
func RegisterRoutes(r *Router, s *Service) {
	r.Get("/orders", s.listOrders)
	r.Post("/orders", s.createOrder, RequirePerm("orders:create"))
	r.Get("/orders/{id}", s.getOrder)
	r.Post("/orders/{id}/pay", s.payOrder)
	r.Post("/orders/{id}/cancel", s.cancelOrder)
	r.Raw("GET", "/dynamic", dynamicHandler())
}
