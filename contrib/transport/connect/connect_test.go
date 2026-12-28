package connecttransport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const proc = "/demo.Echo/Send"

type str = wrapperspb.StringValue
type auth struct{ n atomic.Int32 }

func (a *auth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	a.n.Add(1)
	if c.Token != "token" || c.RemoteAddr == "" || c.Get("x-data") != "sent" {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "NO_TOKEN", "denied")
	}
	return contract.Principal{Subject: "amy", Perms: map[string]struct{}{"send": {}}}, nil
}
func adapter(t *testing.T, opts ...Option) *Adapter {
	t.Helper()
	a, e := New(opts...)
	if e != nil {
		t.Fatal(e)
	}
	return a
}

func TestConnectAdapterSPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return adapter(t) })
	for _, o := range []Option{nil, WithAuthenticator((*auth)(nil)), WithMaxRecvBytes(0), WithValidator(nil), WithMiddleware(nil), WithLogger(nil), WithHandlerOptions(nil), WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequirePerm})} {
		if _, e := New(o); e == nil {
			t.Fatal("accepted bad option")
		}
	}
}
func TestConnectAuthPolicyUnsetFailClosed(t *testing.T) {
	a := adapter(t, WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}))
	s, _ := httpx.New()
	if err := a.Mount(s, "/demo.Echo/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unregistered handler reached") })); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	c := connect.NewClient[str, str](ts.Client(), ts.URL+"/demo.Echo/Unknown")
	if _, err := c.CallUnary(t.Context(), connect.NewRequest(&str{})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("unknown: %v", err)
	}
}
func TestConnectErrorSanitizesInternal(t *testing.T) {
	for _, e := range []error{errors.New("password"), contract.NewError(contract.KindInternal, "SECRET", "password").WithHint("password"), connect.NewError(connect.CodeInternal, errors.New("password"))} {
		ce := ToConnectError(e, nil)
		if ce.Code() != connect.CodeInternal || ce.Message() != "internal server error" || len(ce.Details()) != 0 {
			t.Fatalf("leak %v", ce)
		}
	}
	for _, k := range []contract.ErrorKind{contract.KindInvalidArgument, contract.KindUnauthenticated, contract.KindForbidden, contract.KindNotFound, contract.KindConflict, contract.KindRateLimited, contract.KindUnavailable} {
		e := contract.NewError(k, "X_42", "bad").WithHint("retry").WithViolations(contract.FieldViolation{Field: "name", Message: "blank", Rule: "required"})
		got := FromConnectError(ToConnectError(e, nil))
		if got.Kind() != k || got.Code() != e.Code() || got.Hint() != e.Hint() || got.Message() != e.Message() || !slices.Equal(got.Fields(), e.Fields()) {
			t.Fatalf("roundtrip %+v", got)
		}
	}
}
func TestConnectSinglePort(t *testing.T) {
	v := new(auth)
	var called atomic.Int32
	a := adapter(t, WithAuthenticator(v), WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequirePerm, Perm: "send"}),
		WithMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, r any) (any, error) {
				if !m.HasPrincipal || m.Principal.Subject != "amy" || m.Transport != "connect" || m.Operation != proc || m.TraceParent != "tp" || m.IdempotencyKey != "key" {
					t.Errorf("meta %+v", m)
				}
				called.Add(1)
				return next(ctx, m, r)
			}
		}), WithValidator(func(ctx context.Context, msg any) error {
			if msg.(*str).Value == "" {
				return contract.NewError(contract.KindInvalidArgument, "MISSING", "empty").WithHint("fill in")
			}
			return nil
		}))
	s, e := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithH2C(true), httpx.WithWriteTimeout(0))
	if e != nil {
		t.Fatal(e)
	}
	s.Raw("GET", "/health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }), httpx.Public())
	h := connect.NewUnaryHandler(proc, func(ctx context.Context, r *connect.Request[str]) (*connect.Response[str], error) {
		p, _ := contract.PrincipalFromContext(ctx)
		if r.Msg.Value == "panic" {
			panic("private")
		}
		return connect.NewResponse(wrapperspb.String(p.Subject + r.Msg.Value)), nil
	}, a.HandlerOptions()...)
	if e := a.Mount(s, "/demo.Echo/", h); e != nil {
		t.Fatal(e)
	}
	addr, e := s.Bind(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(t.Context()) }()
	tr := &http.Transport{Protocols: new(http.Protocols)}
	tr.Protocols.SetUnencryptedHTTP2(true)
	defer func() {
		tr.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if e := s.Drain(ctx); e != nil {
			t.Error(e)
		}
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	url := "http://" + addr.Addr
	resp, e := http.Get(url + "/health")
	if e != nil {
		t.Fatal(e)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal(resp.Status)
	}
	for _, protocol := range []string{"connect", "grpc", "grpc-web"} {
		hc := http.DefaultClient
		var opts []connect.ClientOption
		switch protocol {
		case "grpc":
			hc = &http.Client{Transport: tr}
			opts = append(opts, connect.WithGRPC())
		case "grpc-web":
			opts = append(opts, connect.WithGRPCWeb())
		}
		c := connect.NewClient[str, str](hc, url+proc, opts...)
		call := func(val string) (*connect.Response[str], error) {
			req := connect.NewRequest(wrapperspb.String(val))
			req.Header().Set("Authorization", "Bearer token")
			req.Header().Set("X-Data", "sent")
			req.Header().Set("Traceparent", "tp")
			req.Header().Set("Idempotency-Key", "key")
			return c.CallUnary(t.Context(), req)
		}
		got, e := call("!")
		if e != nil || got.Msg.Value != "amy!" {
			t.Fatalf("%s: %v %v", protocol, got, e)
		}
		_, e = call("")
		if connect.CodeOf(e) != connect.CodeInvalidArgument || FromConnectError(e).Hint() != "fill in" {
			t.Fatalf("validation %v", e)
		}
		_, e = call("panic")
		if connect.CodeOf(e) != connect.CodeInternal || strings.Contains(e.Error(), "private") {
			t.Fatalf("panic %v", e)
		}
	}
	if called.Load() != 9 || v.n.Load() != 9 {
		t.Fatalf("middleware %d auth %d", called.Load(), v.n.Load())
	}
}

func TestConnectStreamPerMessageLimit(t *testing.T) {
	a := adapter(t, WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}), WithMaxRecvBytes(32))
	s, _ := httpx.New(httpx.WithWriteTimeout(0))
	h := connect.NewClientStreamHandler(proc, func(ctx context.Context, req *connect.ClientStream[str]) (*connect.Response[str], error) {
		var all string
		for req.Receive() {
			all += req.Msg().Value
		}
		if e := req.Err(); e != nil {
			return nil, e
		}
		return connect.NewResponse(wrapperspb.String(all)), nil
	}, a.HandlerOptions()...)
	if e := a.Mount(s, "/demo.Echo/", h); e != nil {
		t.Fatal(e)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	c := connect.NewClient[str, str](ts.Client(), ts.URL+proc)
	call := c.CallClientStream(t.Context())
	for range 4 {
		if e := call.Send(wrapperspb.String("abcdefghij")); e != nil {
			t.Fatal(e)
		}
	}
	got, e := call.CloseAndReceive()
	if e != nil || got.Msg.Value != strings.Repeat("abcdefghij", 4) {
		t.Fatalf("legal stream: %v %v", got, e)
	}
	call = c.CallClientStream(t.Context())
	_ = call.Send(wrapperspb.String(strings.Repeat("a", 40)))
	if _, e := call.CloseAndReceive(); connect.CodeOf(e) != connect.CodeResourceExhausted {
		t.Fatalf("oversized message: %v", e)
	}
}

func TestConnectStreamCancellation(t *testing.T) {
	a := adapter(t, WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}))
	s, _ := httpx.New(httpx.WithWriteTimeout(0))
	stopped := make(chan struct{})
	h := connect.NewServerStreamHandler(proc, func(ctx context.Context, req *connect.Request[str], stream *connect.ServerStream[str]) error {
		defer close(stopped)
		if err := stream.Send(req.Msg); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}, a.HandlerOptions()...)
	if e := a.Mount(s, "/demo.Echo/", h); e != nil {
		t.Fatal(e)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, e := connect.NewClient[str, str](ts.Client(), ts.URL+proc).CallServerStream(ctx, connect.NewRequest(wrapperspb.String("x")))
	if e != nil {
		t.Fatal(e)
	}
	if !stream.Receive() {
		t.Fatalf("start: %v %v", e, stream.Err())
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("handler not canceled")
	}
}

func TestConnectMountedTransportLifecycle(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		s, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithH2C(true))
		if err != nil {
			t.Fatal(err)
		}
		a := adapter(t, WithAuthenticator(&auth{}), WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}))
		h := connect.NewUnaryHandler(proc, func(_ context.Context, req *connect.Request[str]) (*connect.Response[str], error) {
			return connect.NewResponse(req.Msg), nil
		}, a.HandlerOptions()...)
		if err := a.Mount(s, "/demo.Echo/", h); err != nil {
			t.Fatal(err)
		}
		return s
	})
}

func TestConnectErrorContextAndPassthrough(t *testing.T) {
	if ce := ToConnectError(context.Canceled, nil); ce.Code() != connect.CodeCanceled {
		t.Fatalf("Canceled: got %v", ce)
	}
	if ce := ToConnectError(context.DeadlineExceeded, nil); ce.Code() != connect.CodeDeadlineExceeded {
		t.Fatalf("DeadlineExceeded: got %v", ce)
	}
	pub := connect.NewError(connect.CodeNotFound, errors.New("item missing"))
	if ce := ToConnectError(pub, nil); ce.Code() != connect.CodeNotFound || ce.Message() != "item missing" {
		t.Fatalf("public connect error not preserved: %v", ce)
	}
	for _, code := range []connect.Code{connect.CodeInternal, connect.CodeUnknown, connect.CodeDataLoss} {
		raw := connect.NewError(code, errors.New("secret sql"))
		ce := ToConnectError(raw, nil)
		if ce.Code() != connect.CodeInternal || ce.Message() != "internal server error" {
			t.Fatalf("non-public %v leaked: %v", code, ce)
		}
	}
}

type captureSchemeAuth struct{ scheme, token string }

func (a *captureSchemeAuth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	a.scheme, a.token = c.Scheme, c.Token
	return contract.Principal{Subject: "u"}, nil
}

func TestConnectAuthorizeParsesActualScheme(t *testing.T) {
	ca := &captureSchemeAuth{}
	a := adapter(t, WithAuthenticator(ca), WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}))
	h := http.Header{}
	h.Set("Authorization", "Basic dXNlcjpwYXNz")
	if _, err := a.authorize(t.Context(), proc, h, "127.0.0.1:1234", nil); err != nil {
		t.Fatal(err)
	}
	if ca.scheme != "basic" || ca.token != "dXNlcjpwYXNz" {
		t.Fatalf("got scheme=%q token=%q", ca.scheme, ca.token)
	}
	h.Del("Authorization")
	if _, err := a.authorize(t.Context(), proc, h, "127.0.0.1:1234", nil); err != nil {
		t.Fatal(err)
	}
	if ca.scheme != "" || ca.token != "" {
		t.Fatalf("expected empty scheme/token without header, got %q/%q", ca.scheme, ca.token)
	}
}

func TestConnectNonConnectUnauthenticatedReturns401(t *testing.T) {
	a := adapter(t, WithAuthenticator(&auth{}), WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}))
	s, _ := httpx.New()
	if err := a.Mount(s, "/demo.Echo/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("handler reached")
	})); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, proc, nil)
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on non-Connect unauthenticated request, got %d", rr.Code)
	}
}

func TestConnectMetadataStripsPseudoHeaders(t *testing.T) {
	var gotMeta map[string]string
	a := adapter(t, WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}), WithMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, msg any) (any, error) {
			gotMeta = m.Metadata
			return next(ctx, m, msg)
		}
	}))
	i := interceptor{a}
	h := http.Header{}
	h[":path"] = []string{"/spoof"}
	h[":method"] = []string{"GET"}
	h.Set("X-Valid", "ok")
	_, err := i.invoke(t.Context(), proc, h, connect.Peer{}, nil, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gotMeta[":path"]; ok {
		t.Fatalf("pseudo-header :path leaked: %+v", gotMeta)
	}
	if _, ok := gotMeta[":method"]; ok {
		t.Fatalf("pseudo-header :method leaked: %+v", gotMeta)
	}
	if gotMeta["x-valid"] != "ok" {
		t.Fatalf("missing x-valid: %+v", gotMeta)
	}
}

func TestConnectMountRespectsSmallMaxRecvBytes(t *testing.T) {
	a := adapter(t, WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}), WithMaxRecvBytes(32))
	s, _ := httpx.New()
	if err := a.Mount(s, "/demo.Echo/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf [256]byte
		_, err := r.Body.Read(buf[:])
		var maxErr *http.MaxBytesError
		if !errors.As(err, &maxErr) || maxErr.Limit != 37 {
			t.Errorf("expected MaxBytesError limit 37, got %v", err)
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, proc, strings.NewReader(strings.Repeat("x", 100)))
	req.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(rr, req)
}
