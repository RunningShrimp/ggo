package httpx

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

func TestWriteTimeoutZeroIsExplicitOnly(t *testing.T) {
	for _, o := range []Option{WithReadHeaderTimeout(-1), WithReadTimeout(-1), WithWriteTimeout(-1), WithIdleTimeout(-1), WithListener(nil), WithTLSConfig(nil)} {
		if _, err := New(o); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if s, err := New(WithReadHeaderTimeout(0)); err != nil || s.srv.ReadHeaderTimeout >= 0 {
		t.Fatal("zero must disable, not inherit ReadTimeout")
	}
	for _, explicit := range []bool{false, true} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		cfg := &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert}
		opts := []Option{WithListener(ln), WithTimeout(time.Second)}
		if explicit {
			opts = append(opts, WithWriteTimeout(0), WithReadTimeout(time.Second), WithIdleTimeout(2*time.Second), WithH2C(true))
		} else {
			opts = append(opts, WithTLSConfig(cfg))
		}
		s, err := New(opts...)
		if err != nil {
			t.Fatal(err)
		}
		addr, err := s.Bind(t.Context())
		if err != nil || addr.Addr != ln.Addr().String() || s.srv.ReadHeaderTimeout != 5*time.Second {
			t.Fatalf("bind %+v %v", addr, err)
		}
		if explicit {
			if s.srv.WriteTimeout != 0 || s.srv.ReadTimeout != time.Second || s.srv.IdleTimeout != 2*time.Second || !s.srv.Protocols.HTTP1() || !s.srv.Protocols.UnencryptedHTTP2() {
				t.Fatal("override lost")
			}
		} else if s.srv.WriteTimeout != 6*time.Second || s.srv.TLSConfig == cfg || s.srv.TLSConfig.MinVersion != tls.VersionTLS12 || cfg.MinVersion != 0 || addr.Protocol != "https" {
			t.Fatal("default/tls mismatch")
		}
	}
}

func TestServeTLSAndCleartextHTTP2(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(map[bool]string{false: "h2c", true: "TLS"}[secure], func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			opt := WithH2C(true)
			var transport http.Transport
			if secure {
				fixture := httptest.NewTLSServer(http.NotFoundHandler())
				defer fixture.Close()
				opt = WithTLSConfig(fixture.TLS)
				transport.TLSClientConfig = fixture.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			} else {
				transport.Protocols = new(http.Protocols)
				transport.Protocols.SetUnencryptedHTTP2(true)
			}
			defer transport.CloseIdleConnections()
			s, err := New(WithListener(ln), opt)
			if err != nil {
				t.Fatal(err)
			}
			address, err := s.Bind(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.Serve(t.Context()) }()
			defer func() {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				transport.CloseIdleConnections()
				if err := s.Drain(ctx); err != nil {
					t.Error(err)
				}
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			client := http.Client{Transport: &transport, Timeout: time.Second}
			resp, err := client.Get(address.Protocol + "://" + address.Addr + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 || (secure && resp.TLS == nil) || (!secure && resp.ProtoMajor != 2) {
				t.Fatalf("bad response %s %s", resp.Status, resp.Proto)
			}
		})
	}
}

func TestWrapBuiltinClearsPrincipalAndSetsPattern(t *testing.T) {
	var gotTenant, gotPat string
	var gotHasPrincipal bool
	h := wrapBuiltin("/healthz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTenant = contract.TenantFromContext(r.Context())
		_, gotHasPrincipal = contract.PrincipalFromContext(r.Context())
		gotPat = RoutePattern(r.Context())
		w.WriteHeader(http.StatusOK)
	}), true)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	st := &reqState{}
	ctx := contract.ContextWithPrincipal(req.Context(), contract.Principal{Subject: "spoof", Tenant: "stale"})
	ctx = context.WithValue(ctx, reqStateKey{}, st)
	h.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
	if gotHasPrincipal || gotTenant != "" || gotPat != "/healthz" {
		t.Fatalf("hasPrincipal=%v tenant=%q pat=%q", gotHasPrincipal, gotTenant, gotPat)
	}
}

func TestBindWriteTimeoutUsesMaxEndpointTimeout(t *testing.T) {
	s, err := New(WithAddr("127.0.0.1:0"), WithTimeout(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	Get(s, "/long", func(context.Context, Empty) (Empty, error) {
		return Empty{}, nil
	}, Public(), Timeout(10*time.Second))
	if _, err := s.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Drain(t.Context()) }()
	if got := s.srv.WriteTimeout; got != 15*time.Second {
		t.Fatalf("WriteTimeout = %v, want 15s", got)
	}
}
