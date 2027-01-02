package httpx

import (
	"unsafe" // ggo:allow GGO009 [attempt] // want `unsafe import is not allowed`
)

func nestedBypassDenied(p *byte) unsafe.Pointer { // ggo:allow GGO009 [attempt] // want `unsafe API is not allowed`
	// ggo:allow GGO009 [attempt]
	return unsafe.Add(unsafe.Pointer(p), 1) // want `unsafe API is not allowed` `unsafe API is not allowed`
}
