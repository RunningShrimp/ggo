package connecttransport

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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
	for _, k := range []contract.ErrorKind{contract.KindInvalidArgument, contract.KindUnauthenticated, contract.KindForbidden, contract.KindNotFound, contract.KindConflict, contract.KindRateLimited} {
		e := contract.NewError(k, "X_42", "bad").WithHint("retry").WithViolations(contract.FieldViolation{Field: "name", Message: "blank", Rule: "required"})
		got := FromConnectError(ToConnectError(e, nil))
		if got.Kind() != k || got.Code() != e.Code() || got.Hint() != e.Hint() || got.Message() != e.Message() || !slices.Equal(got.Fields(), e.Fields()) {
			t.Fatalf("roundtrip %+v", got)
		}
	}
	unavail := ToConnectError(contract.NewError(contract.KindUnavailable, "DB_DOWN", "dial tcp 10.0.1.55").WithHint("secret"), nil)
	if unavail.Code() != connect.CodeUnavailable || unavail.Message() != "service unavailable" || len(unavail.Details()) != 0 {
		t.Fatalf("KindUnavailable leaked: %v", unavail)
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
	var wg sync.WaitGroup
	done := make(chan error, 1)
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("serve panic: %v", r)
			}
		}()
		done <- s.Serve(t.Context())
	})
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
		wg.Wait()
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

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestConnectMountStreamOver4MiBWithoutServerMwAndRecordPrincipal(t *testing.T) {
	var logs syncBuf
	var postAuthCalls, invokerCalls atomic.Int32
	s, err := httpx.New(
		httpx.WithMaxBodyBytes(1024),
		httpx.WithWriteTimeout(0),
		httpx.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				postAuthCalls.Add(1)
				next.ServeHTTP(w, r)
			})
		}),
		httpx.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, msg any) (any, error) {
				invokerCalls.Add(1)
				return next(ctx, m, msg)
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	v := new(auth)
	a := adapter(t,
		WithAuthenticator(v),
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
		WithMaxRecvBytes(2<<20),
	)
	h := connect.NewClientStreamHandler(proc, func(_ context.Context, req *connect.ClientStream[str]) (*connect.Response[str], error) {
		var total int
		for req.Receive() {
			total += len(req.Msg().Value)
		}
		if err := req.Err(); err != nil {
			return nil, err
		}
		return connect.NewResponse(wrapperspb.String(fmt.Sprintf("%d", total))), nil
	}, a.HandlerOptions()...)
	if err := a.Mount(s, "/demo.Echo/", h); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()

	chunk := strings.Repeat("a", 1<<20)
	c := connect.NewClient[str, str](ts.Client(), ts.URL+proc)
	stream := c.CallClientStream(t.Context())
	stream.RequestHeader().Set("Authorization", "Bearer token")
	stream.RequestHeader().Set("X-Data", "sent")
	for range 5 {
		if err := stream.Send(wrapperspb.String(chunk)); err != nil {
			t.Fatalf("send chunk: %v", err)
		}
	}
	resp, err := stream.CloseAndReceive()
	if err != nil {
		t.Fatalf("cumulative >4MiB stream failed: %v", err)
	}
	if resp.Msg.Value != fmt.Sprintf("%d", 5<<20) {
		t.Fatalf("got total %q, want %d", resp.Msg.Value, 5<<20)
	}
	if postAuthCalls.Load() != 0 || invokerCalls.Load() != 0 {
		t.Fatalf("server middleware ran on mounted Connect transport: post=%d inv=%d",
			postAuthCalls.Load(), invokerCalls.Load())
	}
	if !strings.Contains(logs.String(), `"principal":"amy"`) {
		t.Fatalf("access log missing recorded principal: %s", logs.String())
	}
}

func TestConnectPanicLogsValueAndStack(t *testing.T) {
	var logs syncBuf
	a := adapter(t,
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}),
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
	)
	i := interceptor{a}
	_, err := i.invoke(t.Context(), proc, http.Header{}, connect.Peer{}, nil, func(context.Context, *spi.CallMeta, any) (any, error) {
		panic("boom-detail")
	})
	if connect.CodeOf(err) != connect.CodeInternal || strings.Contains(err.Error(), "boom-detail") {
		t.Fatalf("unexpected panic error: %v", err)
	}
	out := logs.String()
	if !strings.Contains(out, "boom-detail") || !strings.Contains(out, `"stack":`) {
		t.Fatalf("panic log missing value or stack: %s", out)
	}
}

func TestConnectMetadataStripsSensitiveHeaders(t *testing.T) {
	var gotMeta map[string]string
	a := adapter(t,
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}),
		WithMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, msg any) (any, error) {
				gotMeta = m.Metadata
				return next(ctx, m, msg)
			}
		}),
	)
	i := interceptor{a}
	h := http.Header{}
	h.Set("Authorization", "Bearer secret")
	h.Set("Cookie", "sid=secret")
	h.Set("Proxy-Authorization", "Basic secret")
	h.Set("X-Api-Key", "api-secret")
	h.Set("Baggage", "tenant=secret")
	h.Set("X-Valid", "ok")
	if _, err := i.invoke(t.Context(), proc, h, connect.Peer{}, nil, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"authorization", "cookie", "proxy-authorization", "x-api-key"} {
		if _, exists := gotMeta[k]; exists {
			t.Fatalf("CallMeta.Metadata leaked sensitive header %q", k)
		}
	}
	if gotMeta["baggage"] != "tenant=secret" {
		t.Fatalf("expected baggage preserved: %+v", gotMeta)
	}
	if gotMeta["x-valid"] != "ok" {
		t.Fatalf("missing x-valid: %+v", gotMeta)
	}
}

func TestConnectErrorSanitizesWrappedAndMapsTimeoutCanceledWithCause(t *testing.T) {
	for _, tc := range []struct {
		code connect.Code
		want connect.Code
		msg  string
	}{
		{connect.CodeInternal, connect.CodeInternal, "internal server error"},
		{connect.CodeUnknown, connect.CodeInternal, "internal server error"},
		{connect.CodeDataLoss, connect.CodeInternal, "internal server error"},
		{connect.CodeUnavailable, connect.CodeUnavailable, "service unavailable"},
		{connect.CodeDeadlineExceeded, connect.CodeDeadlineExceeded, "deadline exceeded"},
		{connect.CodeCanceled, connect.CodeCanceled, "request canceled"},
	} {
		raw := fmt.Errorf("downstream: %w", connect.NewError(tc.code, errors.New("secret-host:5432")))
		got := ToConnectError(raw, nil)
		if got.Code() != tc.want || got.Message() != tc.msg || strings.Contains(got.Message(), "secret-host") {
			t.Fatalf("code=%v got=%v", tc.code, got)
		}
	}
	wrappedPub := fmt.Errorf("downstream: %w", connect.NewError(connect.CodeNotFound, errors.New("internal table missing")))
	if got := ToConnectError(wrappedPub, nil); got.Code() != connect.CodeInternal || strings.Contains(got.Message(), "table") {
		t.Fatalf("wrapped downstream NotFound leaked: %v", got)
	}

	dlErr := connect.NewError(connect.CodeDeadlineExceeded, errors.New("rpc timeout"))
	gotDL := FromConnectError(dlErr)
	if gotDL.Kind() != contract.KindUnavailable || gotDL.Code() != "GATEWAY_TIMEOUT" || !errors.Is(gotDL, dlErr) {
		t.Fatalf("FromConnectError DeadlineExceeded: %+v unwrap=%v", gotDL, errors.Unwrap(gotDL))
	}
	cancelErr := connect.NewError(connect.CodeCanceled, errors.New("client gone"))
	gotCancel := FromConnectError(cancelErr)
	if gotCancel.Kind() != contract.KindUnknown || gotCancel.Code() != "REQUEST_CANCELED" || !errors.Is(gotCancel, cancelErr) {
		t.Fatalf("FromConnectError Canceled: %+v unwrap=%v", gotCancel, errors.Unwrap(gotCancel))
	}
	nfErr := connect.NewError(connect.CodeNotFound, errors.New("missing"))
	if gotNF := FromConnectError(nfErr); gotNF.Kind() != contract.KindNotFound || !errors.Is(gotNF, nfErr) {
		t.Fatalf("FromConnectError NotFound missing cause: %+v", gotNF)
	}
}

type failingAuth struct{ err error }

func (f failingAuth) Authenticate(context.Context, contract.Credentials) (contract.Principal, error) {
	return contract.Principal{}, f.err
}

func TestConnectNonContractVerifierErrorNormalizesTo401(t *testing.T) {
	a := adapter(t,
		WithAuthenticator(failingAuth{err: errors.New("jwt parse panic detail")}),
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
	)
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Mount(s, "/demo.Echo/", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler reached")
	})); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, proc, nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected HTTP 401, got %d", rr.Code)
	}
	_, authErr := a.authorize(t.Context(), proc, http.Header{}, "127.0.0.1:1234", nil)
	ce := ToConnectError(authErr, nil)
	if ce.Code() != connect.CodeUnauthenticated || strings.Contains(ce.Message(), "jwt parse") {
		t.Fatalf("expected sanitized CodeUnauthenticated, got %v", ce)
	}
}

func TestConnectWrapUnaryPassesTransformedMessage(t *testing.T) {
	a := adapter(t,
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}),
		WithMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, _ any) (any, error) {
				return next(ctx, m, wrapperspb.String("transformed"))
			}
		}),
	)
	h := connect.NewUnaryHandler(proc, func(_ context.Context, r *connect.Request[str]) (*connect.Response[str], error) {
		return connect.NewResponse(r.Msg), nil
	}, a.HandlerOptions()...)
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Mount(s, "/demo.Echo/", h); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	resp, err := connect.NewClient[str, str](ts.Client(), ts.URL+proc).CallUnary(t.Context(), connect.NewRequest(wrapperspb.String("orig")))
	if err != nil || resp.Msg.Value != "transformed" {
		t.Fatalf("got resp=%v err=%v, want transformed", resp, err)
	}

	a2 := adapter(t,
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}),
		WithMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, _ any) (any, error) {
				return next(ctx, m, connect.NewRequest(wrapperspb.String("replaced-req")))
			}
		}),
	)
	h2 := connect.NewUnaryHandler(proc, func(_ context.Context, r *connect.Request[str]) (*connect.Response[str], error) {
		return connect.NewResponse(r.Msg), nil
	}, a2.HandlerOptions()...)
	s2, _ := httpx.New()
	_ = a2.Mount(s2, "/demo.Echo/", h2)
	ts2 := httptest.NewServer(s2)
	defer ts2.Close()
	resp2, err := connect.NewClient[str, str](ts2.Client(), ts2.URL+proc).CallUnary(t.Context(), connect.NewRequest(wrapperspb.String("orig")))
	if err != nil || resp2.Msg.Value != "replaced-req" {
		t.Fatalf("got resp2=%v err=%v, want replaced-req", resp2, err)
	}
}

type tlsCaptureAuth struct {
	calls atomic.Int32
	tls   atomic.Pointer[tls.ConnectionState]
}

func (a *tlsCaptureAuth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	a.calls.Add(1)
	a.tls.Store(c.TLS)
	return contract.Principal{Subject: "tls-user"}, nil
}

func TestConnectStripPrefixMountAndTLSPropagation(t *testing.T) {
	ta := &tlsCaptureAuth{}
	a := adapter(t,
		WithAuthenticator(ta),
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
	)
	h := connect.NewUnaryHandler(proc, func(_ context.Context, r *connect.Request[str]) (*connect.Response[str], error) {
		return connect.NewResponse(r.Msg), nil
	}, a.HandlerOptions()...)
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Mount(s, "/rpc/", http.StripPrefix("/rpc", h)); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(s)
	defer ts.Close()

	resp, err := connect.NewClient[str, str](ts.Client(), ts.URL+"/rpc"+proc).CallUnary(t.Context(), connect.NewRequest(wrapperspb.String("ok")))
	if err != nil || resp.Msg.Value != "ok" {
		t.Fatalf("StripPrefix mount failed: resp=%v err=%v", resp, err)
	}
	if ta.calls.Load() != 1 {
		t.Fatalf("expected single auth call on StripPrefix mount, got %d", ta.calls.Load())
	}
	if ta.tls.Load() == nil {
		t.Fatal("expected TLS state forwarded to authenticator")
	}

	// Also verify interceptor.invoke forwards TLS from context when checkedProcedure did not match.
	ctx := context.WithValue(t.Context(), tlsStateKey{}, &tls.ConnectionState{Version: tls.VersionTLS13})
	i := interceptor{a}
	_, err = i.invoke(ctx, proc, http.Header{}, connect.Peer{Addr: "127.0.0.1:1234"}, nil, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := ta.tls.Load(); st == nil || st.Version != tls.VersionTLS13 {
		t.Fatalf("expected TLS 1.3 state in interceptor re-auth, got %+v", st)
	}
}

func TestConnectMapperOverridesDirectErrorAndAuthMasksNotFound(t *testing.T) {
	mapper := func(error) *contract.Error {
		return contract.NewError(contract.KindInvalidArgument, "MAPPED", "mapped")
	}
	ce := ToConnectError(connect.NewError(connect.CodeNotFound, errors.New("raw")), mapper)
	if ce.Code() != connect.CodeInvalidArgument {
		t.Fatalf("expected mapper to override direct *connect.Error, got %v", ce)
	}

	a := adapter(t,
		WithAuthenticator(failingAuth{err: contract.NewError(contract.KindNotFound, "NO_USER", "alice missing")}),
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
	)
	_, err := a.authorize(t.Context(), proc, http.Header{}, "127.0.0.1:1234", nil)
	if out := ToConnectError(err, nil); out.Code() != connect.CodeUnauthenticated || strings.Contains(out.Message(), "alice") {
		t.Fatalf("expected KindNotFound masked to Unauthenticated, got %v", out)
	}

	a2 := adapter(t,
		WithAuthenticator(failingAuth{err: contract.NewError(contract.KindUnavailable, "JWKS_DOWN", "10.0.1.55")}),
		WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
	)
	_, err = a2.authorize(t.Context(), proc, http.Header{}, "127.0.0.1:1234", nil)
	if out := ToConnectError(err, nil); out.Code() != connect.CodeUnavailable || out.Message() != "service unavailable" {
		t.Fatalf("expected sanitized Unavailable, got %v", out)
	}
}

func TestConnectMountCallerOptsCannotOverrideMandatoryAndStreamDeadlines(t *testing.T) {
	a := adapter(t, WithProcedurePolicy(proc, ProcedurePolicy{Policy: contract.PolicyPublic}))
	s, err := httpx.New(
		httpx.WithAddr("127.0.0.1:0"),
		httpx.WithReadTimeout(80*time.Millisecond),
		httpx.WithWriteTimeout(80*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	h := connect.NewServerStreamHandler(proc, func(ctx context.Context, _ *connect.Request[str], stream *connect.ServerStream[str]) error {
		time.Sleep(150 * time.Millisecond)
		return stream.Send(wrapperspb.String("after-timeout"))
	}, a.HandlerOptions()...)
	// Caller attempts to inject RequireAuth and small MaxBodyBytes; mandatory options must win.
	if err := a.Mount(s, "/demo.Echo/", h, httpx.RequireAuth(), httpx.MaxBodyBytes(1)); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	// Also test real httpx socket deadlines via Bind+Serve.
	addr, err := s.Bind(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("serve panic: %v", r)
			}
		}()
		_ = s.Serve(t.Context())
	})
	defer func() {
		_ = s.Drain(t.Context())
		wg.Wait()
	}()
	stream, err := connect.NewClient[str, str](http.DefaultClient, "http://"+addr.Addr+proc).
		CallServerStream(t.Context(), connect.NewRequest(wrapperspb.String("go")))
	if err != nil {
		t.Fatal(err)
	}
	if !stream.Receive() || stream.Msg().Value != "after-timeout" {
		t.Fatalf("stream severed by server deadline: err=%v", stream.Err())
	}
}
