package impactmod

// dynamicHandler produces a handler value that is not statically
// resolvable at the registration site.
func dynamicHandler() string {
	return "dynamic"
}

// Refunder is an interface so that Refund dispatches dynamically.
type Refunder interface {
	Refund(id string) string
}

// ledger is a Refunder implementation.
type ledger struct{}

func (l *ledger) Refund(id string) string {
	return "refund:" + id
}

// RefundDispatch invokes Refund through the interface value.
func (s *Service) RefundDispatch(r Refunder, id string) string {
	return r.Refund(id)
}
