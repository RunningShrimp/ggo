package httpx

import (
	"unsafe" // ggo:allow GGO009 [startup-verified struct field offset plan]
)

func allowedOffset(p *byte) unsafe.Pointer { // ggo:allow GGO009 [startup-verified struct field offset plan]
	// ggo:allow GGO009 — startup-verified offset calculation
	return unsafe.Add(unsafe.Pointer(p), 1)
}

func disallowedInBind(p *byte) {
	_ = unsafe.Pointer(p) // want `unsafe API is not allowed`
}
