package resilience_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

type denyingLimiter struct{ err error }

func (l denyingLimiter) Allow(context.Context, string) (bool, time.Duration, error) {
	return false, 1500 * time.Millisecond, l.err
}

func TestAuthAndResilienceErrorCodecJSON(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		kind  contract.ErrorKind
		retry string
	}{
		{"limit", nil, contract.KindRateLimited, "2"},
		{"failure", errors.New("private backend failure"), contract.KindUnavailable, ""},
		{"in flight", nil, contract.KindRateLimited, "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := contract.ContextWithRequestID(contract.ContextWithTraceID(t.Context(), "tid"), "rid")
			req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
			w := httptest.NewRecorder()
			mw, err := resilience.RateLimit(denyingLimiter{tc.err}, nil)
			if err != nil {
				t.Fatal(err)
			}
			denied := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("denied request reached handler") })
			if tc.name == "in flight" {
				mw, err = resilience.MaxInFlight(1, 1500*time.Millisecond)
				if err != nil {
					t.Fatal(err)
				}
				mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mw(denied).ServeHTTP(w, req) })).ServeHTTP(httptest.NewRecorder(), req)
			} else {
				mw(denied).ServeHTTP(w, req)
			}
			var response struct{ Error map[string]string }
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatalf("invalid JSON: %q (%v)", w.Body.String(), err)
			}
			e := response.Error
			if w.Code != tc.kind.HTTPStatus() ||
				!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" ||
				w.Header().Get("Retry-After") != tc.retry ||
				e["code"] != tc.kind.DefaultCode() ||
				e["message"] == "" ||
				e["request_id"] != "rid" ||
				e["trace_id"] != "tid" ||
				strings.Contains(w.Body.String(), "private") {
				t.Fatalf("error response %d %v %v", w.Code, w.Header(), e)
			}
		})
	}
}

type limitCodec struct{ calls int }

func (c *limitCodec) EncodeError(w http.ResponseWriter, _ *http.Request, ce *contract.Error, status int, rid, tid string) error {
	c.calls++
	w.WriteHeader(status)
	_, err := w.Write([]byte(ce.Code() + "/" + rid + "/" + tid))
	return err
}

func TestResilienceCustomErrorCodec(t *testing.T) {
	ctx := contract.ContextWithRequestID(contract.ContextWithTraceID(t.Context(), "tid"), "rid")
	c := new(limitCodec)
	for _, opt := range []resilience.RateLimitOption{nil, resilience.WithErrorCodec(nil), resilience.WithErrorCodec((*limitCodec)(nil))} {
		if _, err := resilience.RateLimitWithOptions(denyingLimiter{}, nil, opt); err == nil {
			t.Fatal("nil option or codec accepted")
		}
	}
	if _, err := resilience.MaxInFlightWithCodec(1, 0, (*limitCodec)(nil)); err == nil {
		t.Fatal("nil codec accepted")
	}
	mw, err := resilience.RateLimitWithOptions(denyingLimiter{errors.New("private")}, nil, resilience.WithErrorCodec(c))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
	w := httptest.NewRecorder()
	denied := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("denied request reached handler") })
	mw(denied).ServeHTTP(w, req)
	if w.Code != 503 || w.Body.String() != "SERVICE_UNAVAILABLE/rid/tid" {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	mw, err = resilience.MaxInFlightWithCodec(1, 0, c)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mw(denied).ServeHTTP(w, req) })).ServeHTTP(httptest.NewRecorder(), req)
	if w.Code != 429 || w.Body.String() != "RATE_LIMITED/rid/tid" || w.Header().Get("Retry-After") != "1" || c.calls != 2 {
		t.Fatalf("got %d %s, calls %d", w.Code, w.Body.String(), c.calls)
	}
}
