// Package hotpath exercises GGO009 alone: core request hot paths must not use
// reflection API calls.
package hotpath

import (
	"net/http"
	"reflect"
)

// compilePlan uses reflection during startup plan compilation: allowed.
func compilePlan(t reflect.Type) int { return t.NumField() }

func makeChecker() func(any) bool {
	return func(v any) bool {
		return reflect.TypeOf(v) != nil // want `reflection API used on request hot path`
	}
}

func bind(t reflect.Type) int {
	return reflect.TypeOf(t).NumField() // want `reflection API used on request hot path`
}

func serve(w http.ResponseWriter, r *http.Request) {
	_ = reflect.TypeFor[http.Request]() // want `reflection API used on request hot path`
}

func validate(t reflect.Type) int {
	return reflect.TypeOf(t).NumMethod() // want `reflection API used on request hot path`
}

func exempt() func(any) bool {
	return func(v any) bool {
		_ = reflect.ValueOf(v) // ggo:allow GGO009 — sanctioned residual
		return false
	}
}
