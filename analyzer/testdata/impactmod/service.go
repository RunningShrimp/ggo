package impactmod

// canAccess reports whether caller may act on an order owned by owner.
func canAccess(owner, caller string) bool {
	return owner == caller
}

// owned wraps canAccess for order-scoped checks.
func owned(owner, caller string) bool {
	return canAccess(owner, caller)
}

// allFor lists every order; listing deliberately bypasses ownership checks.
func allFor() []OrderView {
	return nil
}

func (s *Service) listOrders() []OrderView {
	return allFor()
}

func (s *Service) createOrder(req OrderReq) OrderView {
	return OrderView{SKU: req.SKU, Qty: req.Qty}
}

func (s *Service) getOrder(owner, caller string) OrderView {
	if !owned(owner, caller) {
		return OrderView{}
	}
	return OrderView{SKU: "ord-1"}
}

func (s *Service) payOrder(owner, caller string) string {
	if !owned(owner, caller) {
		return forbidden()
	}
	return errCodeState("paid")
}

func (s *Service) cancelOrder(owner, caller string) string {
	if !owned(owner, caller) {
		return forbidden()
	}
	return errCodeState("cancelled")
}

// errCodeState maps a transition outcome to its error/state code.
func errCodeState(code string) string {
	return code
}
