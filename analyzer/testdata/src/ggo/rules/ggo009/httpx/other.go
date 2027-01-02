package httpx

import (
	"reflect"
	"unsafe" // ggo:allow GGO009 — must not suppress outside bind.go // want `unsafe import is not allowed`
)

func cannotExemptOther(p *byte, rv reflect.Value) {
	_ = unsafe.Pointer(p)  // ggo:allow GGO009 — must not suppress outside bind.go // want `unsafe API is not allowed`
	_ = rv.UnsafePointer() // ggo:allow GGO009 — must not suppress outside bind.go // want `unsafe reflection method is not allowed`
	_ = rv.UnsafeAddr()    // ggo:allow GGO009 — must not suppress outside bind.go // want `unsafe reflection method is not allowed`
}
