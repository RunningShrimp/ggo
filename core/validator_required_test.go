package core

import (
	"reflect"
	"testing"
	"time"
	"unsafe"
)

// makeRequiredCheck 各类型分支与 reflect 语义等价性直测（V-2 去反射回归锚点）。
func TestRequiredCheckKinds(t *testing.T) {
	x := 7
	boolTrue := true
	anyT := reflect.TypeOf((*any)(nil)).Elem()
	now := time.Now()

	str0 := ""
	str1 := "a"
	sliceNil := []int(nil)
	sliceEmpty := []int{}
	sliceFull := []int{1}
	mapNil := map[string]int(nil)
	mapEmpty := map[string]int{}
	mapFull := map[string]int{"a": 1}
	ptrNil := (*int)(nil)
	ptrFull := &x
	ifaceNil := any(nil)
	ifaceTypedNil := any((*int)(nil))
	ifaceFull := any("v")
	timeZero := time.Time{}

	intZero := 0
	intFull := 3

	cases := []struct {
		name string
		ft   reflect.Type
		p    unsafe.Pointer
		want bool
	}{
		{"string-empty", reflect.TypeOf(str0), unsafe.Pointer(&str0), false},
		{"string-full", reflect.TypeOf(str1), unsafe.Pointer(&str1), true},
		{"bool-true", reflect.TypeOf(boolTrue), unsafe.Pointer(&boolTrue), true},
		{"bool-false", reflect.TypeOf(false), unsafe.Pointer(new(bool)), false},
		{"slice-nil", reflect.TypeOf(sliceNil), unsafe.Pointer(&sliceNil), false},
		{"slice-empty", reflect.TypeOf(sliceEmpty), unsafe.Pointer(&sliceEmpty), false},
		{"slice-full", reflect.TypeOf(sliceFull), unsafe.Pointer(&sliceFull), true},
		{"map-nil", reflect.TypeOf(mapNil), unsafe.Pointer(&mapNil), false},
		{"map-empty", reflect.TypeOf(mapEmpty), unsafe.Pointer(&mapEmpty), false},
		{"map-full", reflect.TypeOf(mapFull), unsafe.Pointer(&mapFull), true},
		{"ptr-nil", reflect.TypeOf(ptrNil), unsafe.Pointer(&ptrNil), false},
		{"ptr-full", reflect.TypeOf(ptrFull), unsafe.Pointer(&ptrFull), true},
		{"iface-nil", anyT, unsafe.Pointer(&ifaceNil), false},
		{"iface-typed-nil", anyT, unsafe.Pointer(&ifaceTypedNil), true},
		{"iface-full", anyT, unsafe.Pointer(&ifaceFull), true},
		{"time-zero", reflect.TypeOf(timeZero), unsafe.Pointer(&timeZero), false},
		{"time-now", reflect.TypeOf(now), unsafe.Pointer(&now), true},
		{"int-zero", reflect.TypeOf(intZero), unsafe.Pointer(&intZero), false},
		{"int-full", reflect.TypeOf(intFull), unsafe.Pointer(&intFull), true},
	}
	for _, tc := range cases {
		check := makeRequiredCheck(tc.ft)
		if got := check(tc.p); got != tc.want {
			t.Errorf("%s: required = %v, want %v", tc.name, got, tc.want)
		}
	}
}
