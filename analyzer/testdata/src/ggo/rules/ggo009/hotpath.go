package hotpath

import (
	"net/http"
	"reflect"
	"unsafe"
)

// compilePlan uses reflection during startup plan compilation: allowed.
func compilePlan(t reflect.Type) int { return t.NumField() }

func makeChecker() func(any) bool {
	return func(v any) bool {
		return reflect.TypeOf(v) != nil // want `reflection API used on request hot path`
	}
}

func makeValueAccessor() func(v reflect.Value) int {
	return func(v reflect.Value) int {
		// reflect.Value value-access operations are permitted per Ruling S1-8.
		if v.IsValid() && !v.IsZero() {
			return v.Len()
		}
		return 0
	}
}

func bind(t reflect.Type, f reflect.StructField) string {
	_ = t.NumField()          // want `reflection API used on request hot path`
	_, _ = t.FieldByName("")  // want `reflection API used on request hot path`
	_, _ = t.MethodByName("") // want `reflection API used on request hot path`
	_ = t.Implements(nil)     // want `reflection API used on request hot path`
	return f.Tag.Get("json")  // want `reflection API used on request hot path`
}

func serve(w http.ResponseWriter, r *http.Request) {
	_ = reflect.TypeFor[http.Request]() // want `reflection API used on request hot path`
}

func badUnsafe(p *byte, s string) unsafe.Pointer { // want `unsafe API is not allowed`
	_ = unsafe.StringData(s) // want `unsafe API is not allowed`
	return unsafe.Pointer(p) // want `unsafe API is not allowed`
}

func exemptUnsafe(p *byte) {
	_ = unsafe.Add(unsafe.Pointer(p), 1) // ggo:allow GGO009 — sanctioned residual
}

func exempt() func(any) bool {
	return func(v any) bool {
		_ = reflect.TypeOf(v) // ggo:allow GGO009 — sanctioned residual
		return false
	}
}
