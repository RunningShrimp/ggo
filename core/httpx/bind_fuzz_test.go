package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

type fuzzRole string
type fuzzID int64
type fuzzFlag bool

type fuzzTU struct{ v string }

func (t *fuzzTU) UnmarshalText(b []byte) error {
	if len(b) > 0 && b[0] == '!' {
		return errors.New("bang forbidden")
	}
	t.v = string(b)
	return nil
}

type FuzzEmbVal struct {
	EmbV string `query:"ev" json:"-" validate:"omitempty,min=1,max=16"`
	EmbN int32  `json:"emb_n" validate:"gte=-1000,lte=1000"`
}

type FuzzEmbPtr struct {
	EmbP string `query:"ep" json:"-" validate:"omitempty,min=1,max=16"`
	EmbM uint16 `json:"emb_m" validate:"lte=10000"`
}

type fuzzNested struct {
	Code string `json:"code" validate:"omitempty,min=1,max=8"`
}

func (n *fuzzNested) Validate() error {
	if n.Code == "bad" {
		return errors.New("bad code")
	}
	return nil
}

type fuzzReq struct {
	ID       fuzzRole      `path:"id" json:"-" validate:"required,max=32"`
	I        int           `query:"i" json:"-" validate:"gte=-10000,lte=10000"`
	I8       int8          `query:"i8" json:"-"`
	I16      int16         `query:"i16" json:"-"`
	I32      int32         `query:"i32" json:"-"`
	I64      fuzzID        `query:"i64" json:"-"`
	U        uint          `query:"u" json:"-"`
	U8       uint8         `query:"u8" json:"-"`
	U16      uint16        `query:"u16" json:"-"`
	U32      uint32        `query:"u32" json:"-"`
	U64      uint64        `query:"u64" json:"-"`
	F32      float32       `query:"f32" json:"-"`
	F64      float64       `query:"f64" json:"-"`
	B        fuzzFlag      `query:"b" json:"-"`
	Tags     []string      `query:"tag" json:"-"`
	Hdr      string        `header:"X-Str" json:"-" validate:"omitempty,max=32"`
	Dur      time.Duration `header:"X-Dur" json:"-"`
	TU       fuzzTU        `header:"X-TU" json:"-"`
	OptInt   *int          `query:"oi" json:"-"`
	OptStr   *string       `query:"os" json:"-" validate:"omitempty,max=16"`
	OptPPInt **int         `query:"ppi" json:"-"`
	OptPPStr **string      `query:"pps" json:"-"`
	Nested   *fuzzNested   `json:"nested"`
	Labels   []string      `json:"labels" validate:"dive,min=1,max=16"`
	Items    []fuzzNested  `json:"items" validate:"dive"`
	Arr      [2]string     `json:"arr" validate:"omitempty,dive,min=1,max=8"`
	ArrN     [2]fuzzNested `json:"arr_n" validate:"dive"`
	BodyPP   **int         `json:"bpp"`
	BodyDur  time.Duration `json:"body_dur"`
	BodyTU   fuzzTU        `json:"body_tu"`
	FuzzEmbVal
	*FuzzEmbPtr
}

func (r *fuzzReq) Validate() error {
	if r.ID == "forbidden" {
		return errors.New("forbidden id")
	}
	return nil
}

func (r *fuzzReq) ValidateWithContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.ID == "ctxbad" {
		return contract.NewError(contract.KindInvalidArgument, "CTX_REJECTED", "ctx rejected")
	}
	return nil
}

func newFuzzServer(tb testing.TB) *httpx.Server {
	tb.Helper()
	s, err := httpx.New()
	if err != nil {
		tb.Fatal(err)
	}
	httpx.Post(s, "/fuzz/{id}", func(_ context.Context, r fuzzReq) (map[string]any, error) {
		ep := ""
		if r.FuzzEmbPtr != nil {
			ep = r.EmbP
		}
		var ppi int
		if r.OptPPInt != nil && *r.OptPPInt != nil {
			ppi = **r.OptPPInt
		}
		pps := ""
		if r.OptPPStr != nil && *r.OptPPStr != nil {
			pps = **r.OptPPStr
		}
		return map[string]any{
			"id": string(r.ID), "i64": int64(r.I64), "b": bool(r.B),
			"ev": r.EmbV, "ep": ep, "dur": r.Dur.String(), "tu": r.TU.v,
			"ppi": ppi, "pps": pps, "arr0": r.Arr[0], "arrN0": r.ArrN[0].Code,
		}, nil
	}, httpx.Public())
	if err := s.Build(); err != nil {
		tb.Fatal(err)
	}
	return s
}

func FuzzBindAndValidate(f *testing.F) {
	s := newFuzzServer(f)
	f.Add("ok", "i=1&i8=-2&i16=3&i32=-4&i64=5&u=6&u8=7&u16=8&u32=9&u64=10&f32=1.5&f64=2.5&b=true&tag=a&tag=b&ev=x&ep=y&oi=4&os=s&ppi=7&pps=pp",
		"hdr", "5s", "ok", "application/json",
		[]byte(`{"nested":{"code":"ok"},"labels":["a"],"items":[{"code":"c"}],"arr":["a","b"],"arr_n":[{"code":"x"},{"code":"y"}],"bpp":3,"emb_n":1,"emb_m":2,"body_dur":100,"body_tu":"v"}`))
	f.Add("forbidden", "i=99999&b=nope&f64=NaN&ppi=bad", "bad", "bad", "!no", "application/json",
		[]byte(`{"labels":[""],"items":[{"code":"bad"}],"arr":["",""],"arr_n":[{"code":"bad"},{}]}`))
	f.Add("ctxbad", "pps=toolongstringvalue123", "", "", "", "application/json", []byte(`{"arr":["a","b"]}`))
	f.Add("utf8", "os=%ff", "\xff", "1ms", "ok", "application/json", []byte(`{}`))
	f.Add("empty", "", "", "", "", "application/json", []byte{})
	f.Add("badct", "", "", "", "", "text/plain", []byte(`{}`))
	f.Add("badjson", "", "", "", "", "application/json", []byte(`{"unknown":1}`))

	f.Fuzz(func(t *testing.T, id, rawQuery, hdr, dur, tu, ct string, body []byte) {
		seg := url.PathEscape(id)
		if seg == "" {
			seg = "x"
		}
		target := "/fuzz/" + seg
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
		req.URL.RawQuery = rawQuery
		req.Header["X-Str"] = []string{hdr}
		req.Header["X-Dur"] = []string{dur}
		req.Header["X-Tu"] = []string{tu}
		req.Header["Content-Type"] = []string{ct}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)

		switch rec.Code {
		case http.StatusOK, http.StatusBadRequest, http.StatusUnsupportedMediaType,
			http.StatusUnprocessableEntity, http.StatusNotFound,
			http.StatusMovedPermanently, http.StatusTemporaryRedirect:
		default:
			t.Fatalf("unexpected status %d for id=%q query=%q body=%q resp=%s",
				rec.Code, id, rawQuery, body, rec.Body.String())
		}
		if !utf8.Valid(rec.Body.Bytes()) {
			t.Fatalf("response body is not valid UTF-8: %q", rec.Body.Bytes())
		}
		if rec.Code == http.StatusBadRequest || rec.Code == http.StatusUnsupportedMediaType ||
			rec.Code == http.StatusUnprocessableEntity {
			var env map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("error status %d returned invalid JSON: %v (%s)", rec.Code, err, rec.Body.String())
			}
		}
	})
}

func TestBindUnsafeEmbeddedAndNamedScalars(t *testing.T) {
	s := newFuzzServer(t)

	// Embedded pointer allocated on write via query param, named scalars & double-pointers bound directly.
	req := httptest.NewRequest(http.MethodPost,
		"/fuzz/r1?i64=42&b=true&ev=hello&ep=world&tag=a&tag=b&oi=9&os=opt&ppi=11&pps=dp",
		strings.NewReader(`{"nested":{"code":"ok"},"labels":["x"],"items":[{"code":"y"}],"arr":["p","q"],"arr_n":[{"code":"z"},{}],"bpp":13,"emb_n":5,"emb_m":7}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dur", "2s")
	req.Header.Set("X-TU", "tuval")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "r1" || got["i64"] != float64(42) || got["b"] != true ||
		got["ev"] != "hello" || got["ep"] != "world" || got["dur"] != "2s" || got["tu"] != "tuval" ||
		got["ppi"] != float64(11) || got["pps"] != "dp" || got["arr0"] != "p" || got["arrN0"] != "z" {
		t.Fatalf("unexpected response: %+v", got)
	}

	// Nil embedded pointer with invalid nested item, array dive failure, and invalid UTF-8 header.
	req2 := httptest.NewRequest(http.MethodPost, "/fuzz/ok",
		strings.NewReader(`{"items":[{"code":"bad"}],"labels":[""],"arr":["","ok"],"arr_n":[{"code":"bad"},{}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header["X-Str"] = []string{"\xff"}
	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d body=%s", rec2.Code, rec2.Body.String())
	}
	body2 := rec2.Body.String()
	for _, want := range []string{`"items[0]"`, `"bad code"`, `"labels[0]"`, `"arr[0]"`, `"arr_n[0]"`, `"X-Str"`} {
		if !strings.Contains(body2, want) {
			t.Errorf("missing violation %q in %s", want, body2)
		}
	}

	// ValidateWithContext rejection (pass valid arr so tag checks pass first).
	req3 := httptest.NewRequest(http.MethodPost, "/fuzz/ctxbad", strings.NewReader(`{"arr":["a","b"]}`))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	s.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest || !strings.Contains(rec3.Body.String(), "CTX_REJECTED") {
		t.Fatalf("expected 400 CTX_REJECTED from ValidatorCtx, got status=%d body=%s", rec3.Code, rec3.Body.String())
	}
}
