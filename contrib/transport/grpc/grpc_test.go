package grpctransport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type jsonCodec struct{}

func (jsonCodec) Marshal(v any) (mem.BufferSlice, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (jsonCodec) Unmarshal(data mem.BufferSlice, v any) error {
	return json.Unmarshal(data.Materialize(), v)
}

func (jsonCodec) Name() string { return "json" }

type echoReq struct {
	Msg string `json:"msg"`
}

type echoResp struct {
	Msg     string `json:"msg"`
	Subject string `json:"subject,omitempty"`
}

type staticHTTPVerifier struct {
	token string
	p     contract.Principal
}

func (v staticHTTPVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	if r.Header.Get("Authorization") != "Bearer "+v.token {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "invalid token")
	}
	return v.p, nil
}

func TestInterfaceCompliance(t *testing.T) {
	var _ host.Transport = (*Transport)(nil)
}

func TestNewRejectsNilOption(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

func TestBidirectionalErrorMapping(t *testing.T) {
	cases := []struct {
		kind     contract.ErrorKind
		wantCode codes.Code
		redact   string
	}{
		{contract.KindInvalidArgument, codes.InvalidArgument, ""},
		{contract.KindUnauthenticated, codes.Unauthenticated, ""},
		{contract.KindForbidden, codes.PermissionDenied, ""},
		{contract.KindNotFound, codes.NotFound, ""},
		{contract.KindConflict, codes.AlreadyExists, ""},
		{contract.KindRateLimited, codes.ResourceExhausted, ""},
		{contract.KindUnavailable, codes.Unavailable, unavailableErrorMessage},
		{contract.KindInternal, codes.Internal, internalErrorMessage},
		{contract.KindUnknown, codes.Unknown, internalErrorMessage},
	}

	for _, tc := range cases {
		orig := contract.NewError(tc.kind, "CODE", "secret detail")
		st := ToGRPCStatus(orig, nil)
		if st.Code() != tc.wantCode {
			t.Fatalf("kind %s: got code %v, want %v", tc.kind, st.Code(), tc.wantCode)
		}
		if tc.redact != "" && st.Message() != tc.redact {
			t.Fatalf("kind %s: expected redacted %q, got %q", tc.kind, tc.redact, st.Message())
		}
		if tc.redact == "" && st.Message() != "secret detail" {
			t.Fatalf("kind %s: got message %q", tc.kind, st.Message())
		}
		back := FromGRPCError(st.Err())
		if back.Kind() != tc.kind {
			t.Fatalf("round-trip kind %s: got %s", tc.kind, back.Kind())
		}
	}

	// Plain unknown error must be redacted to Internal.
	st := ToGRPCStatus(errors.New("db password=123"), nil)
	if st.Code() != codes.Internal || strings.Contains(st.Message(), "password") {
		t.Fatalf("expected redacted internal error, got %v %q", st.Code(), st.Message())
	}
}

func TestAuthPoliciesPanicRecoveryAndHostDrain(t *testing.T) {
	lis := bufconn.Listen(1024 * 1024)
	verifier := HTTPVerifierAdapter(staticHTTPVerifier{
		token: "ok-token",
		p: contract.Principal{
			Subject: "alice",
			Perms:   map[string]struct{}{"order:read": {}},
		},
	})

	svcDesc := &grpc.ServiceDesc{
		ServiceName: "test.Echo",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "Public",
				Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					var req echoReq
					if err := dec(&req); err != nil {
						return nil, err
					}
					h := func(ctx context.Context, r any) (any, error) {
						return &echoResp{Msg: r.(*echoReq).Msg}, nil
					}
					return interceptor(ctx, &req, &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Public"}, h)
				},
			},
			{
				MethodName: "Unset",
				Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					var req echoReq
					if err := dec(&req); err != nil {
						return nil, err
					}
					h := func(ctx context.Context, r any) (any, error) { return &echoResp{Msg: "should not run"}, nil }
					return interceptor(ctx, &req, &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Unset"}, h)
				},
			},
			{
				MethodName: "Authed",
				Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					var req echoReq
					if err := dec(&req); err != nil {
						return nil, err
					}
					h := func(ctx context.Context, r any) (any, error) {
						p, _ := contract.PrincipalFromContext(ctx)
						return &echoResp{Msg: r.(*echoReq).Msg, Subject: p.Subject}, nil
					}
					return interceptor(ctx, &req, &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Authed"}, h)
				},
			},
			{
				MethodName: "Admin",
				Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					var req echoReq
					if err := dec(&req); err != nil {
						return nil, err
					}
					h := func(ctx context.Context, r any) (any, error) { return &echoResp{Msg: "ok"}, nil }
					return interceptor(ctx, &req, &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Admin"}, h)
				},
			},
			{
				MethodName: "Panic",
				Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					var req echoReq
					if err := dec(&req); err != nil {
						return nil, err
					}
					h := func(ctx context.Context, r any) (any, error) { panic("boom secret") }
					return interceptor(ctx, &req, &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Panic"}, h)
				},
			},
		},
	}

	tr, err := New(
		WithListener(lis),
		WithLogger(slog.Default()),
		WithVerifier(verifier),
		WithMethodPolicy("/test.Echo/Public", MethodPolicy{Policy: contract.PolicyPublic}),
		WithMethodPolicy("/test.Echo/Authed", MethodPolicy{Policy: contract.PolicyRequireAuth}),
		WithMethodPolicy("/test.Echo/Admin", MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "order:write"}),
		WithMethodPolicy("/test.Echo/Panic", MethodPolicy{Policy: contract.PolicyPublic}),
		WithServerOptions(grpc.ForceServerCodecV2(jsonCodec{})),
		WithRegister(func(s *grpc.Server) {
			s.RegisterService(svcDesc, struct{}{})
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if tr.Role() != host.RoleEntry {
		t.Fatalf("expected RoleEntry, got %v", tr.Role())
	}

	h, err := host.New(host.WithTransports(tr), host.WithShutdownTimeout(2*time.Second))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	hostCtx, cancelHost := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	done := make(chan error, 1)
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("host.Run panic: %v", r)
			}
		}()
		done <- h.Run(hostCtx)
	})
	defer func() {
		cancelHost()
		if err := <-done; err != nil {
			t.Errorf("host.Run: %v", err)
		}
		wg.Wait()
	}()

	time.Sleep(40 * time.Millisecond)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(jsonCodec{})),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Public succeeds.
	var resp echoResp
	if err := conn.Invoke(context.Background(), "/test.Echo/Public", &echoReq{Msg: "hi"}, &resp); err != nil {
		t.Fatalf("Public: %v", err)
	}
	if resp.Msg != "hi" {
		t.Fatalf("Public got %+v", resp)
	}

	// Unset fails closed with PermissionDenied.
	if err := conn.Invoke(context.Background(), "/test.Echo/Unset", &echoReq{}, &resp); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("Unset expected PermissionDenied, got %v", err)
	}

	// Authed without token -> Unauthenticated.
	if err := conn.Invoke(context.Background(), "/test.Echo/Authed", &echoReq{}, &resp); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("Authed without token expected Unauthenticated, got %v", err)
	}

	// Authed with valid token -> succeeds with Principal.
	authCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer ok-token"))
	if err := conn.Invoke(authCtx, "/test.Echo/Authed", &echoReq{Msg: "me"}, &resp); err != nil {
		t.Fatalf("Authed with token: %v", err)
	}
	if resp.Subject != "alice" {
		t.Fatalf("expected subject alice, got %q", resp.Subject)
	}

	// Admin with missing perm -> PermissionDenied.
	if err := conn.Invoke(authCtx, "/test.Echo/Admin", &echoReq{}, &resp); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("Admin expected PermissionDenied, got %v", err)
	}

	// Panic recovery returns sanitized codes.Internal.
	err = conn.Invoke(context.Background(), "/test.Echo/Panic", &echoReq{}, &resp)
	if status.Code(err) != codes.Internal || strings.Contains(err.Error(), "boom") {
		t.Fatalf("Panic expected sanitized Internal, got %v", err)
	}
}

func TestStreamInterceptorsFailClosedAndPropagatePrincipal(t *testing.T) {
	lis := bufconn.Listen(1024 * 1024)
	verifier := HTTPVerifierAdapter(staticHTTPVerifier{
		token: "ok-token",
		p:     contract.Principal{Subject: "bob", Perms: map[string]struct{}{"stream:read": {}}},
	})
	streamDesc := &grpc.ServiceDesc{
		ServiceName: "test.Stream",
		HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{
			{
				StreamName:    "Unset",
				ServerStreams: true,
				Handler: func(_ any, ss grpc.ServerStream) error {
					return ss.SendMsg(&echoResp{Msg: "should not run"})
				},
			},
			{
				StreamName:    "Authed",
				ServerStreams: true,
				Handler: func(_ any, ss grpc.ServerStream) error {
					p, _ := contract.PrincipalFromContext(ss.Context())
					return ss.SendMsg(&echoResp{Msg: "ok", Subject: p.Subject})
				},
			},
		},
	}

	tr, err := New(
		WithListener(lis),
		WithVerifier(verifier),
		WithMethodPolicy("/test.Stream/Authed", MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "stream:read"}),
		WithServerOptions(grpc.ForceServerCodecV2(jsonCodec{})),
		WithRegister(func(s *grpc.Server) { s.RegisterService(streamDesc, struct{}{}) }),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h, err := host.New(host.WithTransports(tr), host.WithShutdownTimeout(2*time.Second))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	done := make(chan error, 1)
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("host.Run panic: %v", r)
			}
		}()
		done <- h.Run(ctx)
	})
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("host.Run: %v", err)
		}
		wg.Wait()
	}()
	time.Sleep(40 * time.Millisecond)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(jsonCodec{})),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Unset streaming RPC fails closed with PermissionDenied.
	stUnset, err := conn.NewStream(context.Background(), &grpc.StreamDesc{ServerStreams: true}, "/test.Stream/Unset")
	if err != nil {
		t.Fatalf("NewStream Unset: %v", err)
	}
	var resp echoResp
	if err := stUnset.RecvMsg(&resp); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("stream Unset expected PermissionDenied, got %v", err)
	}

	// Authed streaming RPC without token -> Unauthenticated.
	stNoAuth, err := conn.NewStream(context.Background(), &grpc.StreamDesc{ServerStreams: true}, "/test.Stream/Authed")
	if err != nil {
		t.Fatalf("NewStream Authed no-auth: %v", err)
	}
	if err := stNoAuth.RecvMsg(&resp); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("stream Authed without token expected Unauthenticated, got %v", err)
	}

	// Authed streaming RPC with valid token & perm -> receives Principal.Subject.
	authCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer ok-token"))
	stOK, err := conn.NewStream(authCtx, &grpc.StreamDesc{ServerStreams: true}, "/test.Stream/Authed")
	if err != nil {
		t.Fatalf("NewStream Authed ok: %v", err)
	}
	if err := stOK.RecvMsg(&resp); err != nil {
		t.Fatalf("stream Authed RecvMsg: %v", err)
	}
	if resp.Subject != "bob" {
		t.Fatalf("expected subject bob from wrapped stream ctx, got %q", resp.Subject)
	}
}

type grpcAuth struct{ creds contract.Credentials }

func (a *grpcAuth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	a.creds = c
	return contract.Principal{Subject: c.Token}, nil
}
func TestAuthenticatorGRPCNoHTTPRequest(t *testing.T) {
	if AuthenticatorAdapter((*grpcAuth)(nil)) != nil {
		t.Fatal("typed nil accepted")
	}
	a := new(grpcAuth)
	md := metadata.Pairs("authorization", "Bearer abc", "x-custom", "data")
	p, err := AuthenticatorAdapter(a)(t.Context(), md)
	if err != nil || p.Subject != "abc" || a.creds.Scheme != "bearer" || a.creds.Get("X-Custom") != "data" {
		t.Fatalf("unexpected gRPC authentication: %v %v", p, err)
	}
	a.creds.Metadata["x-custom"][0] = "changed"
	if md.Get("x-custom")[0] != "data" {
		t.Fatal("incoming metadata aliased")
	}
}

func TestSPIMiddlewareCrossTransportParity(t *testing.T) {
	if _, err := New(WithUnaryInterceptors(UnaryInvokerMiddleware(nil))); err == nil {
		t.Fatal("nil middleware accepted")
	}
	stop := errors.New("stop")
	var order string
	it := UnaryInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
			if m.Transport != "grpc" || m.Operation != "/svc/Echo" || !m.HasPrincipal || m.Principal.Subject != "joe" || m.IdempotencyKey != "id" || m.TraceParent != "parent" {
				t.Errorf("meta %+v", m)
			}
			order += "a"
			defer func() { order += "z" }()
			return next(ctx, m, in)
		}
	})
	ctx := metadata.NewIncomingContext(contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "joe"}), metadata.Pairs("traceparent", "parent", "idempotency-key", "id"))
	_, err := it(ctx, "42", &grpc.UnaryServerInfo{FullMethod: "/svc/Echo"}, func(_ context.Context, in any) (any, error) { order += in.(string); return nil, stop })
	if order != "a42z" || !errors.Is(err, stop) {
		t.Fatalf("%s %v", order, err)
	}
}

func TestGRPCErrorMappingSanitizesNonPublicStatusCodes(t *testing.T) {
	u := errorMappingInterceptor(nil)
	s := streamErrorMappingInterceptor(nil)
	for _, code := range []codes.Code{codes.Internal, codes.Unknown, codes.DataLoss} {
		rawErr := status.Error(code, "SELECT * FROM secrets; stack trace")
		_, gotU := u(t.Context(), nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) { return nil, rawErr })
		if status.Code(gotU) != code || status.Convert(gotU).Message() != internalErrorMessage {
			t.Fatalf("unary %v not sanitized: %v", code, gotU)
		}
		gotS := s(nil, wrappedServerStream{ctx: t.Context()}, &grpc.StreamServerInfo{}, func(any, grpc.ServerStream) error { return rawErr })
		if status.Code(gotS) != code || status.Convert(gotS).Message() != internalErrorMessage {
			t.Fatalf("stream %v not sanitized: %v", code, gotS)
		}
	}
	pubErr := status.Error(codes.NotFound, "order missing")
	_, gotPub := u(t.Context(), nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) { return nil, pubErr })
	if status.Code(gotPub) != codes.NotFound || status.Convert(gotPub).Message() != "order missing" {
		t.Fatalf("public status altered: %v", gotPub)
	}
}

func TestGRPCAuthClearsPrincipalOnPublicAndUnsetPaths(t *testing.T) {
	spoofed := contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "spoofed"})
	policies := map[string]MethodPolicy{"/svc/Pub": {Policy: contract.PolicyPublic}}
	var sawPrincipal bool
	_, err := authInterceptor(policies, nil, nil, slog.Default())(spoofed, nil, &grpc.UnaryServerInfo{FullMethod: "/svc/Pub"}, func(ctx context.Context, _ any) (any, error) {
		_, sawPrincipal = contract.PrincipalFromContext(ctx)
		return "ok", nil
	})
	if err != nil || sawPrincipal {
		t.Fatalf("unary public leaked principal: err=%v saw=%v", err, sawPrincipal)
	}
	sawPrincipal = false
	err = streamAuthInterceptor(policies, nil, nil, slog.Default())(nil, wrappedServerStream{ctx: spoofed}, &grpc.StreamServerInfo{FullMethod: "/svc/Pub"}, func(_ any, ss grpc.ServerStream) error {
		_, sawPrincipal = contract.PrincipalFromContext(ss.Context())
		return nil
	})
	if err != nil || sawPrincipal {
		t.Fatalf("stream public leaked principal: err=%v saw=%v", err, sawPrincipal)
	}
}

func TestGRPCMethodPolicyValidationAndVerifierFailFast(t *testing.T) {
	cases := []struct {
		name string
		opts []Option
	}{
		{"empty perm", []Option{WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyRequirePerm})}},
		{"whitespace perm", []Option{WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "  "})}},
		{"unset policy", []Option{WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyUnset})}},
		{"out of range policy", []Option{WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyRequirePerm + 1})}},
		{"duplicate method", []Option{
			WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyPublic}),
			WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyPublic}),
		}},
		{"require auth without verifier", []Option{WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyRequireAuth})}},
		{"require perm without verifier", []Option{WithMethodPolicy("/svc/A", MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "x"})}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.opts...); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestGRPCUnaryInvokerMiddlewareStripsPseudoHeaders(t *testing.T) {
	var gotMeta map[string]string
	it := UnaryInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
			gotMeta = m.Metadata
			return next(ctx, m, in)
		}
	})
	md := metadata.MD{":method": {"POST"}, ":path": {"/spoof"}, "x-ok": {"yes"}}
	ctx := metadata.NewIncomingContext(t.Context(), md)
	_, _ = it(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/svc/Echo"}, func(context.Context, any) (any, error) { return nil, nil })
	if _, ok := gotMeta[":method"]; ok {
		t.Fatalf("pseudo-header :method leaked: %+v", gotMeta)
	}
	if _, ok := gotMeta[":path"]; ok {
		t.Fatalf("pseudo-header :path leaked: %+v", gotMeta)
	}
	if gotMeta["x-ok"] != "yes" {
		t.Fatalf("expected normal header x-ok, got %+v", gotMeta)
	}
}

func TestGRPCStreamInvokerMiddlewareAndSensitiveHeaders(t *testing.T) {
	if StreamInvokerMiddleware(nil) != nil {
		t.Fatal("nil stream middleware accepted")
	}
	if _, err := New(WithStreamInterceptors(nil)); err == nil {
		t.Fatal("nil stream interceptor accepted")
	}
	var gotMeta *spi.CallMeta
	var order string
	lis := bufconn.Listen(1024 * 1024)
	streamDesc := &grpc.ServiceDesc{
		ServiceName: "test.StreamMw",
		HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{
			{
				StreamName:    "Echo",
				ServerStreams: true,
				Handler: func(_ any, ss grpc.ServerStream) error {
					order += "h"
					return ss.SendMsg(&echoResp{Msg: "ok"})
				},
			},
		},
	}
	tr, err := New(
		WithListener(lis),
		WithMethodPolicy("/test.StreamMw/Echo", MethodPolicy{Policy: contract.PolicyPublic}),
		WithStreamInterceptors(StreamInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
				gotMeta = m
				order += "a"
				defer func() { order += "z" }()
				return next(ctx, m, in)
			}
		})),
		WithServerOptions(grpc.ForceServerCodecV2(jsonCodec{})),
		WithRegister(func(s *grpc.Server) { s.RegisterService(streamDesc, struct{}{}) }),
	)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	done := make(chan error, 1)
	if _, err := tr.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("serve panic: %v", r)
			}
		}()
		done <- tr.Serve(t.Context())
	})
	defer func() {
		_ = tr.Drain(t.Context())
		<-done
		wg.Wait()
	}()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(jsonCodec{})),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs(
		"authorization", "Bearer secret",
		"cookie", "sid=secret",
		"proxy-authorization", "Basic secret",
		"x-api-key", "k-secret",
		"baggage", "tenant=secret",
		"x-safe", "yes",
	))
	st, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, "/test.StreamMw/Echo")
	if err != nil {
		t.Fatal(err)
	}
	var resp echoResp
	if err := st.RecvMsg(&resp); err != nil {
		t.Fatal(err)
	}
	if order != "ahz" || gotMeta == nil || gotMeta.Transport != "grpc" || gotMeta.Operation != "/test.StreamMw/Echo" {
		t.Fatalf("stream middleware mismatch: order=%q meta=%+v", order, gotMeta)
	}
	for _, k := range []string{"authorization", "cookie", "proxy-authorization", "x-api-key"} {
		if _, exists := gotMeta.Metadata[k]; exists {
			t.Fatalf("stream CallMeta.Metadata leaked sensitive header %q", k)
		}
	}
	if gotMeta.Metadata["baggage"] != "tenant=secret" {
		t.Fatalf("expected baggage preserved in stream metadata: %+v", gotMeta.Metadata)
	}
	if gotMeta.Metadata["x-safe"] != "yes" {
		t.Fatalf("missing x-safe in stream metadata: %+v", gotMeta.Metadata)
	}
}

func TestGRPCBindOnlyDrainClosesListener(t *testing.T) {
	tr, err := New(WithAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	tr.mu.Lock()
	ln := tr.listener
	tr.mu.Unlock()
	if err := tr.Drain(t.Context()); err != nil {
		t.Fatalf("Drain after Bind-only failed: %v", err)
	}
	if _, err := ln.Accept(); err == nil {
		t.Fatal("expected listener closed after Bind-only Drain")
	}
}

func TestGRPCSingularInterceptorRejected(t *testing.T) {
	uInt := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		return h(ctx, req)
	}
	if _, err := New(WithServerOptions(grpc.UnaryInterceptor(uInt))); err == nil {
		t.Fatal("expected error rejecting grpc.UnaryInterceptor")
	}
	sInt := func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		return h(srv, ss)
	}
	if _, err := New(WithServerOptions(grpc.StreamInterceptor(sInt))); err == nil {
		t.Fatal("expected error rejecting grpc.StreamInterceptor")
	}
}

func TestGRPCStatusDetailsPriorityAndCanceled(t *testing.T) {
	orig := contract.NewError(contract.KindInvalidArgument, "BAD_ORDER", "invalid order").
		WithHint("check sku").
		WithViolations(contract.FieldViolation{Field: "sku", Rule: "required", Message: "missing"})
	st := ToGRPCStatus(orig, nil)
	got := FromGRPCError(st.Err())
	if got.Kind() != orig.Kind() || got.Code() != orig.Code() || got.Message() != orig.Message() ||
		got.Hint() != orig.Hint() || !slices.Equal(got.Fields(), orig.Fields()) {
		t.Fatalf("status detail roundtrip mismatch: got=%+v", got)
	}

	wrappedDL := contract.NewError(contract.KindConflict, "LOCK_BUSY", "lock busy").WithCause(context.DeadlineExceeded)
	if s := ToGRPCStatus(wrappedDL, nil); s.Code() != codes.AlreadyExists {
		t.Fatalf("expected explicit *contract.Error to beat DeadlineExceeded, got %v", s.Code())
	}
	wrappedCancel := contract.NewError(contract.KindNotFound, "MISSING", "missing").WithCause(context.Canceled)
	if s := ToGRPCStatus(wrappedCancel, nil); s.Code() != codes.NotFound {
		t.Fatalf("expected explicit *contract.Error to beat Canceled, got %v", s.Code())
	}

	dlSt := ToGRPCStatus(context.DeadlineExceeded, nil)
	if dlSt.Code() != codes.DeadlineExceeded {
		t.Fatalf("expected DeadlineExceeded, got %v", dlSt.Code())
	}
	dlCE := FromGRPCError(dlSt.Err())
	if dlCE.Kind() != contract.KindUnavailable || dlCE.Code() != "GATEWAY_TIMEOUT" || dlCE.Unwrap() == nil {
		t.Fatalf("FromGRPCError DeadlineExceeded: %+v", dlCE)
	}

	cSt := ToGRPCStatus(context.Canceled, nil)
	if cSt.Code() != codes.Canceled {
		t.Fatalf("expected Canceled, got %v", cSt.Code())
	}
	cCE := FromGRPCError(cSt.Err())
	if cCE.Kind() != contract.KindUnknown || cCE.Code() != "REQUEST_CANCELED" || cCE.Unwrap() == nil {
		t.Fatalf("FromGRPCError Canceled: %+v", cCE)
	}
}

func TestGRPCAuthNonContractErrorNormalizesToUnauthenticated(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	verifier := func(context.Context, metadata.MD) (contract.Principal, error) {
		return contract.Principal{}, errors.New("db password leaked")
	}
	policies := map[string]MethodPolicy{"/svc/Sec": {Policy: contract.PolicyRequireAuth}}
	_, uErr := authInterceptor(policies, verifier, nil, logger)(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/Sec"},
		func(context.Context, any) (any, error) { t.Fatal("handler reached"); return nil, nil })
	if status.Code(uErr) != codes.Unauthenticated || strings.Contains(uErr.Error(), "password") {
		t.Fatalf("unary non-contract auth err: %v", uErr)
	}
	sErr := streamAuthInterceptor(policies, verifier, nil, logger)(nil, wrappedServerStream{ctx: t.Context()}, &grpc.StreamServerInfo{FullMethod: "/svc/Sec"},
		func(any, grpc.ServerStream) error { t.Fatal("stream handler reached"); return nil })
	if status.Code(sErr) != codes.Unauthenticated || strings.Contains(sErr.Error(), "password") {
		t.Fatalf("stream non-contract auth err: %v", sErr)
	}
	if !strings.Contains(logs.String(), "grpc auth verification failed") {
		t.Fatalf("expected auth failure warning logged, got %q", logs.String())
	}
}

func TestGRPCAuthMasksNotFoundAndPreservesUnavailableAndMapperPriority(t *testing.T) {
	policies := map[string]MethodPolicy{"/svc/Sec": {Policy: contract.PolicyRequireAuth}}
	nfVerifier := func(context.Context, metadata.MD) (contract.Principal, error) {
		return contract.Principal{}, contract.NewError(contract.KindNotFound, "USER_MISSING", "alice not found")
	}
	_, err := authInterceptor(policies, nfVerifier, nil, slog.Default())(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/Sec"},
		func(context.Context, any) (any, error) { t.Fatal("handler reached"); return nil, nil })
	if status.Code(err) != codes.Unauthenticated || strings.Contains(err.Error(), "alice") {
		t.Fatalf("KindNotFound must be masked to Unauthenticated, got %v", err)
	}

	unavailVerifier := func(context.Context, metadata.MD) (contract.Principal, error) {
		return contract.Principal{}, contract.NewError(contract.KindUnavailable, "JWKS_DOWN", "dial tcp 10.0.1.55:2379")
	}
	_, err = authInterceptor(policies, unavailVerifier, nil, slog.Default())(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/Sec"},
		func(context.Context, any) (any, error) { t.Fatal("handler reached"); return nil, nil })
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() != unavailableErrorMessage {
		t.Fatalf("expected sanitized Unavailable, got %v", err)
	}

	// mapGRPCError must consult mapper first and sanitize Unavailable & wrapped downstream status errors.
	mapper := func(error) *contract.Error {
		return contract.NewError(contract.KindInvalidArgument, "MAPPED", "mapped error")
	}
	mapped := mapGRPCError(status.Error(codes.NotFound, "raw"), mapper)
	if status.Code(mapped) != codes.InvalidArgument {
		t.Fatalf("expected mapper to override downstream status, got %v", mapped)
	}
	unavail := mapGRPCError(status.Error(codes.Unavailable, "dial tcp 10.0.1.55:2379"), nil)
	if status.Code(unavail) != codes.Unavailable || status.Convert(unavail).Message() != unavailableErrorMessage {
		t.Fatalf("expected sanitized Unavailable, got %v", unavail)
	}
	wrapped := mapGRPCError(fmt.Errorf("etcd: %w", status.Error(codes.NotFound, "internal key")), nil)
	if status.Code(wrapped) != codes.Internal || strings.Contains(wrapped.Error(), "internal key") {
		t.Fatalf("expected wrapped downstream status redacted to Internal, got %v", wrapped)
	}
}
