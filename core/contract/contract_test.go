package contract_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
)

func TestContractErrorImmutableAndResolveOrder(t *testing.T) {
	t.Run("with methods never mutate receiver", func(t *testing.T) {
		base := contract.NewError(contract.KindInvalidArgument, "BAD_INPUT", "invalid payload")
		v := []contract.FieldViolation{{Field: "email", Rule: "required", Message: "required"}}

		withHint := base.WithHint("provide email")
		withCode := base.WithCode("EMAIL_MISSING")
		cause := errors.New("root cause")
		withCause := base.WithCause(cause)
		withViolations := base.WithViolations(v...)

		// Mutating caller slice must not affect stored violations.
		v[0].Field = "tampered"

		if base.Hint() != "" {
			t.Fatalf("base hint mutated: %q", base.Hint())
		}
		if base.Code() != "BAD_INPUT" {
			t.Fatalf("base code mutated: %q", base.Code())
		}
		if base.Unwrap() != nil {
			t.Fatalf("base cause mutated: %v", base.Unwrap())
		}
		if len(base.Fields()) != 0 {
			t.Fatalf("base violations mutated: %v", base.Fields())
		}

		if withHint.Hint() != "provide email" || withHint.Code() != "BAD_INPUT" {
			t.Fatalf("unexpected withHint: code=%q hint=%q", withHint.Code(), withHint.Hint())
		}
		if withCode.Code() != "EMAIL_MISSING" || withCode.Message() != "invalid payload" {
			t.Fatalf("unexpected withCode: code=%q msg=%q", withCode.Code(), withCode.Message())
		}
		if !errors.Is(withCause, cause) {
			t.Fatalf("expected withCause to unwrap to root cause")
		}

		gotFields := withViolations.Fields()
		if len(gotFields) != 1 || gotFields[0].Field != "email" {
			t.Fatalf("unexpected violations: %+v", gotFields)
		}
		// Mutating returned slice must not affect stored violations.
		gotFields[0].Field = "caller-mutated"
		if withViolations.Fields()[0].Field != "email" {
			t.Fatalf("Fields() did not return defensive clone")
		}
	})

	t.Run("kind meta table covers all kinds", func(t *testing.T) {
		cases := []struct {
			kind       contract.ErrorKind
			httpStatus int
			grpcCode   string
			public     bool
		}{
			{contract.KindUnknown, http.StatusInternalServerError, "UNKNOWN", false},
			{contract.KindInvalidArgument, http.StatusBadRequest, "INVALID_ARGUMENT", true},
			{contract.KindUnauthenticated, http.StatusUnauthorized, "UNAUTHENTICATED", true},
			{contract.KindForbidden, http.StatusForbidden, "PERMISSION_DENIED", true},
			{contract.KindNotFound, http.StatusNotFound, "NOT_FOUND", true},
			{contract.KindConflict, http.StatusConflict, "ALREADY_EXISTS", true},
			{contract.KindRateLimited, http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", true},
			{contract.KindInternal, http.StatusInternalServerError, "INTERNAL", false},
			{contract.KindUnavailable, http.StatusServiceUnavailable, "UNAVAILABLE", false},
		}
		for _, tc := range cases {
			if got := tc.kind.HTTPStatus(); got != tc.httpStatus {
				t.Errorf("kind %d HTTPStatus = %d, want %d", tc.kind, got, tc.httpStatus)
			}
			if got := tc.kind.GRPCCode(); got != tc.grpcCode {
				t.Errorf("kind %d GRPCCode = %q, want %q", tc.kind, got, tc.grpcCode)
			}
			if got := tc.kind.Public(); got != tc.public {
				t.Errorf("kind %d Public = %v, want %v", tc.kind, got, tc.public)
			}
			if tc.kind.DefaultCode() == "" {
				t.Errorf("kind %d DefaultCode is empty", tc.kind)
			}
		}
	})

	t.Run("resolve priority and sanitization", func(t *testing.T) {
		if ce, status := contract.ResolveError(nil, nil); ce != nil || status != 0 {
			t.Fatalf("expected (nil, 0) for nil err, got (%v, %d)", ce, status)
		}

		// 1. *contract.Error beats context.DeadlineExceeded and mapper.
		wrapped := fmt.Errorf("load order: %w: %w",
			contract.NewError(contract.KindNotFound, "ORDER_NOT_FOUND", "order missing"),
			context.DeadlineExceeded,
		)
		mapper := func(error) *contract.Error {
			return contract.NewError(contract.KindConflict, "MAPPER_HIT", "should not win")
		}
		ce, status := contract.ResolveError(wrapped, mapper)
		if status != http.StatusNotFound || ce.Code() != "ORDER_NOT_FOUND" {
			t.Fatalf("priority 1 failed: status=%d code=%q", status, ce.Code())
		}

		// 2. Custom ErrorMapper beats stdlib errors.
		mappedCE, mappedStatus := contract.ResolveError(context.DeadlineExceeded, mapper)
		if mappedStatus != http.StatusConflict || mappedCE.Code() != "MAPPER_HIT" {
			t.Fatalf("priority 2 failed: status=%d code=%q", mappedStatus, mappedCE.Code())
		}

		// 3. DeadlineExceeded -> 504 GATEWAY_TIMEOUT.
		dlCE, dlStatus := contract.ResolveError(fmt.Errorf("rpc: %w", context.DeadlineExceeded), nil)
		if dlStatus != http.StatusGatewayTimeout || dlCE.Code() != "GATEWAY_TIMEOUT" {
			t.Fatalf("deadline failed: status=%d code=%q", dlStatus, dlCE.Code())
		}

		// 3. Canceled -> 499 REQUEST_CANCELED with slog.LevelInfo.
		cCE, cStatus := contract.ResolveError(fmt.Errorf("client closed: %w", context.Canceled), nil)
		if cStatus != 499 || cCE.Code() != "REQUEST_CANCELED" || cCE.LogLevel() != slog.LevelInfo {
			t.Fatalf("canceled failed: status=%d code=%q level=%v", cStatus, cCE.Code(), cCE.LogLevel())
		}

		// 4. Internal and unknown errors never leak message, hint, or cause.
		internalErr := contract.NewError(contract.KindInternal, "DB_SECRET", "password=hunter2").
			WithHint("check /etc/secret").
			WithCause(errors.New("pg://admin:secret"))
		resInt, statusInt := contract.ResolveError(internalErr, nil)
		if statusInt != http.StatusInternalServerError {
			t.Fatalf("internal status = %d, want 500", statusInt)
		}
		if resInt.Message() != "internal server error" || resInt.Hint() != "" {
			t.Fatalf("internal leaked: msg=%q hint=%q", resInt.Message(), resInt.Hint())
		}
		if strings.Contains(resInt.Error(), "hunter2") || strings.Contains(resInt.Error(), "secret") {
			t.Fatalf("internal Error() leaked secret: %q", resInt.Error())
		}

		resUnk, statusUnk := contract.ResolveError(errors.New("dsn=postgres://secret"), nil)
		if statusUnk != http.StatusInternalServerError || resUnk.Message() != "internal server error" {
			t.Fatalf("unknown leaked: status=%d msg=%q", statusUnk, resUnk.Message())
		}
		if strings.Contains(resUnk.Error(), "postgres") {
			t.Fatalf("unknown Error() leaked secret: %q", resUnk.Error())
		}

		// Unavailable errors redact raw message/hint while preserving GATEWAY_TIMEOUT (504).
		unavailCause := errors.New("redis://admin:secret@10.0.0.1:6379")
		unavailErr := contract.NewError(contract.KindUnavailable, "REDIS_DOWN", "redis://secret").
			WithHint("check /etc/redis.conf").
			WithCause(unavailCause)
		resUnavail, statusUnavail := contract.ResolveError(unavailErr, nil)
		if statusUnavail != http.StatusServiceUnavailable || resUnavail.Code() != "SERVICE_UNAVAILABLE" {
			t.Fatalf("unavailable = (%d, %q), want (503, SERVICE_UNAVAILABLE)", statusUnavail, resUnavail.Code())
		}
		if resUnavail.Message() != "service unavailable" || resUnavail.Hint() != "" {
			t.Fatalf("unavailable leaked: msg=%q hint=%q", resUnavail.Message(), resUnavail.Hint())
		}
		if strings.Contains(resUnavail.Error(), "secret") || !errors.Is(resUnavail, unavailCause) {
			t.Fatalf("unavailable Error()=%q or lost cause", resUnavail.Error())
		}
		toCE, toStatus := contract.ResolveError(context.DeadlineExceeded, nil)
		if toStatus != http.StatusGatewayTimeout || toCE.Code() != "GATEWAY_TIMEOUT" || toCE.Message() != "gateway timeout" {
			t.Fatalf("timeout = (%d, %q, %q)", toStatus, toCE.Code(), toCE.Message())
		}

		// Wrapped typed-nil *contract.Error must not panic and must fall through safely.
		var typedNilErr *contract.Error
		wrappedNil := fmt.Errorf("wrap typed nil: %w", typedNilErr)
		nilCE, nilStatus := contract.ResolveError(wrappedNil, nil)
		if nilStatus != http.StatusInternalServerError || nilCE.Message() != "internal server error" {
			t.Fatalf("typed-nil ResolveError = (%+v, %d), want 500 internal server error", nilCE, nilStatus)
		}
		nilMapped, nilMappedStatus := contract.ResolveError(wrappedNil, mapper)
		if nilMappedStatus != http.StatusConflict || nilMapped.Code() != "MAPPER_HIT" {
			t.Fatalf("typed-nil did not fall through to mapper: status=%d code=%q", nilMappedStatus, nilMapped.Code())
		}
	})

	t.Run("error spec fields", func(t *testing.T) {
		spec := contract.ErrorSpec{
			Status:      http.StatusConflict,
			Code:        "ORDER_DUPLICATE",
			Description: "order already exists",
		}
		if spec.Status != 409 || spec.Code != "ORDER_DUPLICATE" || spec.Description == "" {
			t.Fatalf("unexpected spec: %+v", spec)
		}
	})
}

func TestPrincipalCloneIsolation(t *testing.T) {
	orig := contract.Principal{
		Subject: "user-1",
		Tenant:  "t-1",
		Roles:   []string{"admin"},
		Perms:   map[string]struct{}{"orders:read": {}},
		Claims: map[string]any{
			"scope": "all",
			"tags":  []string{"vip"},
			"meta":  map[string]any{"region": "us"},
		},
	}

	ctx := contract.ContextWithPrincipal(context.Background(), orig)

	// Mutate original after injection.
	orig.Roles[0] = "guest"
	orig.Perms["orders:delete"] = struct{}{}
	orig.Claims["scope"] = "none"
	orig.Claims["tags"].([]string)[0] = "tampered"
	orig.Claims["meta"].(map[string]any)["region"] = "tampered"

	got1, ok := contract.PrincipalFromContext(ctx)
	if !ok {
		t.Fatal("expected principal in context")
	}
	if !got1.HasRole("admin") || !got1.HasPerm("orders:read") || got1.HasPerm("orders:delete") {
		t.Fatalf("principal mutated via original: %+v", got1)
	}
	if got1.Claims["scope"] != "all" ||
		got1.Claims["tags"].([]string)[0] != "vip" ||
		got1.Claims["meta"].(map[string]any)["region"] != "us" {
		t.Fatalf("principal claims mutated via original: %+v", got1.Claims)
	}

	// Mutate first read copy.
	got1.Roles[0] = "hacker"
	delete(got1.Perms, "orders:read")
	got1.Claims["scope"] = "evil"
	got1.Claims["tags"].([]string)[0] = "evil"
	got1.Claims["meta"].(map[string]any)["region"] = "evil"

	got2, ok := contract.PrincipalFromContext(ctx)
	if !ok {
		t.Fatal("expected principal on second read")
	}
	if !got2.HasRole("admin") || !got2.HasPerm("orders:read") || got2.Claims["scope"] != "all" ||
		got2.Claims["tags"].([]string)[0] != "vip" ||
		got2.Claims["meta"].(map[string]any)["region"] != "us" {
		t.Fatalf("principal mutated via prior read: %+v", got2)
	}

	if _, ok := contract.PrincipalFromContext(context.Background()); ok {
		t.Fatal("expected false when no principal present")
	}
}

type stubVerifier struct{}

func (s *stubVerifier) Verify(context.Context, *http.Request) (contract.Principal, error) {
	return contract.Principal{Subject: "ok"}, nil
}

func TestAuthPolicyAndSchemeValidation(t *testing.T) {
	if contract.PolicyUnset != 0 || contract.PolicyPublic != 1 ||
		contract.PolicyRequireAuth != 2 || contract.PolicyRequirePerm != 3 {
		t.Fatalf("unexpected AuthPolicy enum values")
	}

	var typedNil *stubVerifier
	scheme := contract.AuthScheme{Name: "bearer", Type: "http", Scheme: "bearer"}

	if err := contract.ValidateAuthScheme(scheme, nil); err == nil {
		t.Fatal("expected error for nil verifier")
	}
	if err := contract.ValidateAuthScheme(scheme, typedNil); err == nil {
		t.Fatal("expected error for typed-nil verifier")
	}
	if err := contract.ValidateAuthScheme(contract.AuthScheme{Name: "bad name", Type: "http", Scheme: "bearer"}, &stubVerifier{}); err == nil {
		t.Fatal("expected error for invalid scheme name")
	}

	reg := make(map[string]contract.AuthVerifier)
	if err := contract.RegisterAuthScheme(reg, scheme, &stubVerifier{}); err != nil {
		t.Fatalf("unexpected register error: %v", err)
	}
	if err := contract.RegisterAuthScheme(reg, scheme, &stubVerifier{}); err == nil {
		t.Fatal("expected error for duplicate scheme name")
	}
}

func TestClearPrincipal(t *testing.T) {
	ctx := contract.ContextWithPrincipal(context.Background(), contract.Principal{Subject: "alice"})
	if p, ok := contract.PrincipalFromContext(ctx); !ok || p.Subject != "alice" {
		t.Fatalf("expected alice, got %+v ok=%v", p, ok)
	}
	cleared := contract.ClearPrincipal(ctx)
	if p, ok := contract.PrincipalFromContext(cleared); ok || p.Subject != "" {
		t.Fatalf("expected cleared principal, got %+v ok=%v", p, ok)
	}
}

func TestErrorAndKindHelpers(t *testing.T) {
	ce := contract.NewError(contract.KindConflict, "DUP", "duplicate")
	if ce.HTTPStatus() != http.StatusConflict {
		t.Fatalf("HTTPStatus = %d, want 409", ce.HTTPStatus())
	}
	if ce.WithCode("").Code() != contract.KindConflict.DefaultCode() {
		t.Fatalf("WithCode(\"\") = %q, want %q", ce.WithCode("").Code(), contract.KindConflict.DefaultCode())
	}
	if ce.GRPCCode() != "ALREADY_EXISTS" {
		t.Fatalf("GRPCCode = %q, want ALREADY_EXISTS", ce.GRPCCode())
	}
	canceledCE, canceledStatus := contract.ResolveError(context.Canceled, nil)
	if canceledStatus != 499 || canceledCE.GRPCCode() != "CANCELED" {
		t.Fatalf("canceled = (%d, %q), want (499, CANCELED)", canceledStatus, canceledCE.GRPCCode())
	}
	if contract.KindForbidden.LogLevel() != slog.LevelWarn {
		t.Fatalf("LogLevel = %v, want WARN", contract.KindForbidden.LogLevel())
	}
	if contract.KindNotFound.String() != "not_found" {
		t.Fatalf("String = %q, want not_found", contract.KindNotFound.String())
	}
}

func TestPrincipalCloneBytesTypedAndCycles(t *testing.T) {
	cyclicMap := map[string]any{"k": "v"}
	cyclicMap["self"] = cyclicMap
	cyclicSlice := make([]any, 1)
	cyclicSlice[0] = cyclicSlice
	raw := []byte("secret")
	nums := []int{1, 2}
	typedMap := map[string]int{"a": 1}

	orig := contract.Principal{
		Subject: "u",
		Claims: map[string]any{
			"raw":  raw,
			"nums": nums,
			"tmap": typedMap,
			"cmap": cyclicMap,
			"cslc": cyclicSlice,
		},
	}
	cp := orig.Clone()
	raw[0] = 'X'
	nums[0] = 99
	typedMap["a"] = 99
	cyclicMap["k"] = "mutated"

	if string(cp.Claims["raw"].([]byte)) != "secret" {
		t.Fatalf("[]byte claim aliased: %q", cp.Claims["raw"].([]byte))
	}
	if cp.Claims["nums"].([]int)[0] != 1 {
		t.Fatalf("[]int claim aliased: %v", cp.Claims["nums"])
	}
	if cp.Claims["tmap"].(map[string]int)["a"] != 1 {
		t.Fatalf("map[string]int claim aliased: %v", cp.Claims["tmap"])
	}
	if cp.Claims["cmap"].(map[string]any)["k"] != "v" {
		t.Fatalf("cyclic map claim aliased: %v", cp.Claims["cmap"])
	}
	if cp.Claims["cslc"].([]any)[0] == nil {
		t.Fatal("cyclic slice self reference lost")
	}
}

func TestCheckedOptionNilTargetAndCredentialsCaseInsensitive(t *testing.T) {
	opt := contract.CheckedOption(true, "bad", func(v *int) { *v = 1 })
	if err := opt(nil); err == nil {
		t.Fatal("expected error for nil CheckedOption target")
	}
	c := contract.Credentials{Metadata: map[string][]string{"X-Api-Key": {"k1"}}}
	if got := c.Get("x-api-key"); got != "k1" {
		t.Fatalf("Credentials.Get = %q, want k1", got)
	}
	adapter := contract.HTTPAuthAdapter(&stubVerifier{})
	if _, err := adapter.Authenticate(nil, c); err == nil {
		t.Fatal("expected error for nil ctx in HTTPAuthAdapter.Authenticate")
	}
}
