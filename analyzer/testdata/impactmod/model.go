package impactmod

// OrderReq is the create-order request payload.
type OrderReq struct {
	SKU string
	Qty int
}

// OrderView is the order representation returned to callers.
type OrderView struct {
	SKU string
	Qty int
}

// Service is the fixture application service.
type Service struct{}
