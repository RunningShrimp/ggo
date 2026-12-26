package core

import (
	"net/http"
	"reflect"
	"testing"
	"time"
	"unsafe"
)

func TestValidatorRejectsFormatOnNonString(t *testing.T) {
	t.Run("time.Time with datetime", func(t *testing.T) {
		type req struct {
			At time.Time `json:"at" validate:"datetime"`
		}
		_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"m", func(r *Router) {
			Post(r, "/t", func(*Context, *req) (*Empty, error) { return nil, nil }, Public())
		}}))
		if err == nil {
			t.Fatal("expected NewApp to reject datetime format on time.Time")
		}
	})

	t.Run("int64 with uuid", func(t *testing.T) {
		type req struct {
			ID int64 `json:"id" validate:"uuid"`
		}
		_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"m", func(r *Router) {
			Post(r, "/u", func(*Context, *req) (*Empty, error) { return nil, nil }, Public())
		}}))
		if err == nil {
			t.Fatal("expected NewApp to reject uuid format on int64")
		}
	})

	t.Run("*string with email", func(t *testing.T) {
		type req struct {
			Email *string `json:"email" validate:"email"`
		}
		_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"m", func(r *Router) {
			Post(r, "/e", func(*Context, *req) (*Empty, error) { return nil, nil }, Public())
		}}))
		if err == nil {
			t.Fatal("expected NewApp to reject email format on *string")
		}
	})
}

func TestValidatorArrayRequiredNoOOB(t *testing.T) {
	var a1Zero [1]byte
	a1NonZero := [1]byte{0x42}
	var a16Zero [16]byte
	a16NonZero := [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	var a0 [0]byte

	var c64Zero complex64
	c64NonZero := complex64(1 + 2i)
	var c128Zero complex128
	c128NonZero := complex128(3i)
	var upZero uintptr
	upNonZero := uintptr(7)
	var chNil chan int
	chFull := make(chan int)
	var fnNil func()
	fnFull := func() {}
	var uptrNil unsafe.Pointer
	uptrFull := unsafe.Pointer(&a1NonZero)

	cases := []struct {
		name string
		ft   reflect.Type
		p    unsafe.Pointer
		want bool
	}{
		{"array0", reflect.TypeOf(a0), unsafe.Pointer(&a0), false},
		{"array1-zero", reflect.TypeOf(a1Zero), unsafe.Pointer(&a1Zero), false},
		{"array1-nonzero", reflect.TypeOf(a1NonZero), unsafe.Pointer(&a1NonZero), true},
		{"array16-zero", reflect.TypeOf(a16Zero), unsafe.Pointer(&a16Zero), false},
		{"array16-nonzero", reflect.TypeOf(a16NonZero), unsafe.Pointer(&a16NonZero), true},
		{"complex64-zero", reflect.TypeOf(c64Zero), unsafe.Pointer(&c64Zero), false},
		{"complex64-nonzero", reflect.TypeOf(c64NonZero), unsafe.Pointer(&c64NonZero), true},
		{"complex128-zero", reflect.TypeOf(c128Zero), unsafe.Pointer(&c128Zero), false},
		{"complex128-nonzero", reflect.TypeOf(c128NonZero), unsafe.Pointer(&c128NonZero), true},
		{"uintptr-zero", reflect.TypeOf(upZero), unsafe.Pointer(&upZero), false},
		{"uintptr-nonzero", reflect.TypeOf(upNonZero), unsafe.Pointer(&upNonZero), true},
		{"chan-nil", reflect.TypeOf(chNil), unsafe.Pointer(&chNil), false},
		{"chan-full", reflect.TypeOf(chFull), unsafe.Pointer(&chFull), true},
		{"func-nil", reflect.TypeOf(fnNil), unsafe.Pointer(&fnNil), false},
		{"func-full", reflect.TypeOf(fnFull), unsafe.Pointer(&fnFull), true},
		{"unsafepointer-nil", reflect.TypeOf(uptrNil), unsafe.Pointer(&uptrNil), false},
		{"unsafepointer-full", reflect.TypeOf(uptrFull), unsafe.Pointer(&uptrFull), true},
	}

	for _, tc := range cases {
		check := makeRequiredCheck(tc.ft)
		if got := check(tc.p); got != tc.want {
			t.Errorf("%s: required = %v, want %v", tc.name, got, tc.want)
		}
	}

	// End-to-end via NewApp for [1]byte and [16]byte JSON fields.
	type arrReq struct {
		Small [1]byte  `json:"small" validate:"required"`
		Big   [16]byte `json:"big" validate:"required"`
	}
	a, r := testApp(t)
	Post(r, "/arr", func(*Context, *arrReq) (*Empty, error) { return nil, nil }, Public())

	rec := doReq(t, a.Handler(), http.MethodPost, "/arr", []byte(`{"small":[0],"big":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0]}`), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("zero arrays: status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, a.Handler(), http.MethodPost, "/arr", []byte(`{"small":[1],"big":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,1]}`), nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("non-zero arrays: status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestValidatorRejectsUnknownRuleAndRuneLength(t *testing.T) {
	t.Run("typo requried", func(t *testing.T) {
		type req struct {
			Name string `json:"name" validate:"requried"`
		}
		_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"m", func(r *Router) {
			Post(r, "/r", func(*Context, *req) (*Empty, error) { return nil, nil }, Public())
		}}))
		if err == nil {
			t.Fatal("expected NewApp to reject unknown rule requried")
		}
	})

	t.Run("malformed min=abc", func(t *testing.T) {
		type req struct {
			Name string `json:"name" validate:"min=abc"`
		}
		_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"m", func(r *Router) {
			Post(r, "/r", func(*Context, *req) (*Empty, error) { return nil, nil }, Public())
		}}))
		if err == nil {
			t.Fatal("expected NewApp to reject min=abc")
		}
	})

	t.Run("missing value min and oneof and omitempty value", func(t *testing.T) {
		for _, tag := range []string{"min", "oneof", "omitempty=true"} {
			if _, err := parseValidateRules(tag); err == nil {
				t.Errorf("parseValidateRules(%q) succeeded, want error", tag)
			}
		}
	})

	t.Run("bare omitempty accepted", func(t *testing.T) {
		type req struct {
			Remark string `json:"remark" validate:"omitempty,max=2"`
		}
		a, r := testApp(t)
		Post(r, "/r", func(*Context, *req) (*Empty, error) { return nil, nil }, Public())

		// "张三" is 6 bytes, 2 runes: must satisfy max=2.
		rec := doReq(t, a.Handler(), http.MethodPost, "/r", []byte(`{"remark":"张三"}`), nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("张三 max=2: status = %d body=%s", rec.Code, rec.Body.String())
		}
		// "张三丰" is 3 runes: must fail max=2.
		rec = doReq(t, a.Handler(), http.MethodPost, "/r", []byte(`{"remark":"张三丰"}`), nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("张三丰 max=2: status = %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("url rejects malformed scheme", func(t *testing.T) {
		v := formatValidator("url")
		if v("http://") {
			t.Error("http:// without host must be rejected")
		}
		if v("ftp://example.com") {
			t.Error("ftp:// must be rejected")
		}
		if v("https://example.com/a?b=1") != true {
			t.Error("valid https URL must be accepted")
		}
	})
}
