package obs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/kit/obs"
)

type stubHealth struct{ err error }

func (h stubHealth) Name() string                 { return "db" }
func (h stubHealth) Health(context.Context) error { return h.err }

func TestNewLoggerMultiHandlerTraceExtractorAndRecursiveRedact(t *testing.T) {
	var buf bytes.Buffer
	lvl := new(slog.LevelVar)
	lvl.Set(slog.LevelInfo)

	logger, err := obs.NewLogger(
		obs.WithServiceName("orders"),
		obs.WithLevelVar(lvl),
		obs.WithWriter(&buf),
		obs.WithTraceExtractor(func(context.Context) (string, string) {
			return "trace-abc", "span-123"
		}),
	)
	if err != nil {
		t.Fatalf("NewLogger failed: %v", err)
	}

	// Verify dynamic level change.
	lvl.Set(slog.LevelDebug)
	logger.DebugContext(context.Background(), "hello",
		slog.Group("auth", slog.String("password", "pw-secret"), slog.String("user", "alice")),
		slog.Any("meta", map[string]any{"token": "tok-secret", "ok": true}),
	)

	line := buf.String()
	if strings.Contains(line, "pw-secret") || strings.Contains(line, "tok-secret") {
		t.Fatalf("secret leaked in log line: %s", line)
	}
	if !strings.Contains(line, "trace-abc") || !strings.Contains(line, "span-123") {
		t.Fatalf("missing trace extractor IDs in log line: %s", line)
	}

	// Verify r.Clone() compatibility with slog.NewMultiHandler (no cross-handler mutation).
	var b1, b2 bytes.Buffer
	l1, err := obs.NewLogger(
		obs.WithServiceName("svc"),
		obs.WithWriter(&b1),
		obs.WithTraceExtractor(func(context.Context) (string, string) { return "t-multi", "s-multi" }),
	)
	if err != nil {
		t.Fatal(err)
	}
	h2 := slog.NewJSONHandler(&b2, nil)
	multi := slog.New(slog.NewMultiHandler(l1.Handler(), h2))
	multi.InfoContext(context.Background(), "fanout")

	if !strings.Contains(b1.String(), "t-multi") {
		t.Fatalf("obs handler missing trace_id: %s", b1.String())
	}
	if strings.Contains(b2.String(), "t-multi") {
		t.Fatalf("sibling handler was mutated with trace_id: %s", b2.String())
	}
}

func TestAdminServerTransportHealthMetricsAndBindSafety(t *testing.T) {
	// Default refuses non-loopback/non-private wildcard bind.
	if _, err := obs.NewAdminServer(obs.WithAdminAddr(":0")); err == nil {
		t.Fatal("expected wildcard bind :0 to be rejected by default")
	}

	hr, err := host.NewHealthRunner(host.WithHealthComponents(stubHealth{err: errors.New("down")}))
	if err != nil {
		t.Fatal(err)
	}
	metricsHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "custom_metric 1\n")
	})
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))

	srv, err := obs.NewAdminServer(
		obs.WithAdminAddr("127.0.0.1:0"),
		obs.WithHealthRunner(hr),
		obs.WithMetricsHandler(metricsHandler),
		obs.WithAdminLogger(log),
		obs.WithPprof(false),
	)
	if err != nil {
		t.Fatalf("NewAdminServer failed: %v", err)
	}
	var _ host.Transport = srv
	if srv.Role() != host.RoleAdmin {
		t.Fatalf("Role() = %v, want RoleAdmin", srv.Role())
	}

	addr, err := srv.Bind(context.Background())
	if err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(context.Background()) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Drain(ctx)
		if err := <-errCh; err != nil {
			t.Errorf("Serve error: %v", err)
		}
	}()

	resp, err := http.Get("http://" + addr.Addr + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("/readyz status = %d, want 503", resp.StatusCode)
	}
	var rep host.HealthReport
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		t.Fatalf("decode readyz JSON: %v", err)
	}
	if rep.Ready || rep.Status != "degraded" {
		t.Fatalf("unexpected report: %+v", rep)
	}

	mresp, err := http.Get("http://" + addr.Addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer mresp.Body.Close()
	body, _ := io.ReadAll(mresp.Body)
	if string(body) != "custom_metric 1\n" {
		t.Fatalf("/metrics body = %q", body)
	}
}

func TestObsReviewFixesLoggerNilAndRecursiveScrub(t *testing.T) {
	if _, err := obs.NewAdminServer(obs.WithAdminLogger(nil)); err == nil {
		t.Fatal("expected WithAdminLogger(nil) to return error")
	}
	var buf bytes.Buffer
	l, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter(&buf))
	if err != nil {
		t.Fatal(err)
	}
	cyc := map[string]any{}
	cyc["self"] = cyc
	l.WithGroup("cookie_jar").Info("req",
		slog.String("note", "inside-sensitive-group"),
	)
	l.Info("safe",
		slog.String("hdr", "Bearer super-secret-jwt"),
		slog.Any("headers", map[string]string{"X-API-Key": "raw-api-key", "ok": "yes"}),
		slog.String("credit_card", "4111-1111-1111-1111"),
		slog.String("id_card", "110101199001011234"),
		slog.Any("cyc", cyc),
	)
	line := buf.String()
	for _, leak := range []string{"inside-sensitive-group", "super-secret-jwt", "raw-api-key", "4111-1111-1111-1111", "110101199001011234"} {
		if strings.Contains(line, leak) {
			t.Fatalf("secret %q leaked in log: %s", leak, line)
		}
	}
	if !strings.Contains(line, "<cycle>") {
		t.Fatalf("expected cycle marker in log: %s", line)
	}
}

func TestAdminAndLoggerExtraOptions(t *testing.T) {
	var buf bytes.Buffer
	l, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter(&buf), obs.WithSensitiveKeys("custom_secret"))
	if err != nil {
		t.Fatal(err)
	}
	l.Info("msg", slog.String("custom_secret", "top-secret-value"))
	if strings.Contains(buf.String(), "top-secret-value") {
		t.Fatalf("custom_secret leaked: %s", buf.String())
	}
	admin, err := obs.NewAdminServer(
		obs.WithAdminName("custom-admin"),
		obs.WithAdminAddr("0.0.0.0:0"),
		obs.WithAllowPublicAdminBind(true),
		obs.WithAdminLogger(l),
	)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	if admin.Name() != "custom-admin" {
		t.Fatalf("admin.Name() = %q, want custom-admin", admin.Name())
	}
}

type strVal string

func (s strVal) String() string { return string(s) }

type jsonSecret struct{ val string }

func (s *jsonSecret) MarshalJSON() ([]byte, error) {
	return []byte(`{"token":"` + s.val + `"}`), nil
}

func TestLoggerScrubDoublePointerJSONMarshaler(t *testing.T) {
	var buf bytes.Buffer
	l, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter(&buf))
	if err != nil {
		t.Fatal(err)
	}
	ptr := &jsonSecret{val: "double-ptr-secret"}
	l.Info("msg", slog.Any("s", &ptr))
	out := buf.String()
	if strings.Contains(out, "double-ptr-secret") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("double-pointer json.Marshaler secret not redacted: %s", out)
	}
}

func TestLoggerScrubTypesDSNsLevelAndTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	l, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter(&buf))
	if err != nil {
		t.Fatal(err)
	}
	cycHdr := http.Header{"Authorization": {"Bearer hdr-secret"}, "X-Safe": {"ok"}}
	var nilStr *strVal
	l.Info("scrub",
		slog.Any("err_val", errors.New("connect postgres://admin:dbpass@db/app")),
		slog.Any("err_nil", error(nil)),
		slog.Any("str_nil", nilStr),
		slog.Any("str_val", strVal("Basic dXNlcjpwYXNz")),
		slog.Any("raw_bytes", []byte("redis://:redispw@localhost:6379")),
		slog.Any("strs", []string{"ok", "Bearer slice-secret"}),
		slog.Any("hdr", cycHdr),
		slog.Any("mstr", map[string][]string{"Cookie": {"sid=123"}, "Accept": {"application/json", "Basic abc"}}),
	)
	out := buf.String()
	for _, leak := range []string{"dbpass", "dXNlcjpwYXNz", "redispw", "slice-secret", "hdr-secret", "sid=123", "Basic abc"} {
		if strings.Contains(out, leak) {
			t.Fatalf("secret %q leaked: %s", leak, out)
		}
	}
	if !strings.Contains(out, "application/json") {
		t.Fatalf("safe value lost: %s", out)
	}

	// WithLevel + WithLevelVar compose without clobbering caller's LevelVar in either order.
	for _, tc := range []struct {
		name string
		opts func(*slog.LevelVar) []obs.LoggerOption
	}{
		{"level-then-var", func(lv *slog.LevelVar) []obs.LoggerOption {
			return []obs.LoggerOption{obs.WithServiceName("s"), obs.WithWriter(io.Discard), obs.WithLevel(slog.LevelDebug), obs.WithLevelVar(lv)}
		}},
		{"var-then-level", func(lv *slog.LevelVar) []obs.LoggerOption {
			return []obs.LoggerOption{obs.WithServiceName("s"), obs.WithWriter(io.Discard), obs.WithLevelVar(lv), obs.WithLevel(slog.LevelDebug)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lv := new(slog.LevelVar)
			lv.Set(slog.LevelWarn)
			if _, err := obs.NewLogger(tc.opts(lv)...); err != nil {
				t.Fatal(err)
			}
			if lv.Level() != slog.LevelWarn {
				t.Fatalf("caller LevelVar clobbered: got %v, want WARN", lv.Level())
			}
		})
	}
	var dbgBuf bytes.Buffer
	dl, err := obs.NewLogger(obs.WithServiceName("s"), obs.WithWriter(&dbgBuf), obs.WithLevel(slog.LevelDebug))
	if err != nil {
		t.Fatal(err)
	}
	dl.Debug("visible")
	if !strings.Contains(dbgBuf.String(), "visible") {
		t.Fatalf("WithLevel(Debug) did not enable debug logs: %s", dbgBuf.String())
	}

	// traceHandler keeps request_id alongside trace_id and falls back when extractor returns empty.
	var tbuf bytes.Buffer
	tl, err := obs.NewLogger(obs.WithServiceName("s"), obs.WithWriter(&tbuf), obs.WithTraceExtractor(func(context.Context) (string, string) { return "", "" }))
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.ContextWithRequestID(contract.ContextWithTraceID(t.Context(), "ctx-tid"), "ctx-rid")
	tl.InfoContext(ctx, "fallback")
	if !strings.Contains(tbuf.String(), "ctx-tid") || !strings.Contains(tbuf.String(), "ctx-rid") {
		t.Fatalf("missing fallback trace_id/request_id: %s", tbuf.String())
	}
	tbuf.Reset()
	tl2, err := obs.NewLogger(obs.WithServiceName("s"), obs.WithWriter(&tbuf), obs.WithTraceExtractor(func(context.Context) (string, string) { return "ext-tid", "ext-sid" }))
	if err != nil {
		t.Fatal(err)
	}
	tl2.InfoContext(ctx, "ext")
	if !strings.Contains(tbuf.String(), "ext-tid") || !strings.Contains(tbuf.String(), "ext-sid") || !strings.Contains(tbuf.String(), "ctx-rid") {
		t.Fatalf("request_id dropped with extractor: %s", tbuf.String())
	}
}

func TestLoggerReflectScrubQuotedCredsNormalizationAndTypedNilWriter(t *testing.T) {
	// WithWriter rejects typed-nil io.Writer.
	if _, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter((*bytes.Buffer)(nil))); err == nil {
		t.Fatal("expected typed-nil writer rejected")
	}

	type nestedCred struct {
		First    string
		Ptr      *string
		Next     *nestedCred
		Pass     string `json:"password"`
		Hidden   string `json:"-"`
		APIKey   string `json:"api-key"`
		Customer string `json:"customer-email"`
	}
	type rawHolder struct {
		Body json.RawMessage
		List []nestedCred
		Dict map[string]nestedCred
		Safe string
	}
	node := &nestedCred{
		First:    "public-first",
		Pass:     "struct-pw-secret",
		Hidden:   "hidden-json-minus",
		APIKey:   "struct-apikey-secret",
		Customer: "alice@example.com",
	}
	node.Ptr = &node.First
	node.Next = node

	var buf bytes.Buffer
	l, err := obs.NewLogger(
		obs.WithServiceName("svc"),
		obs.WithWriter(&buf),
		obs.WithSensitiveKeys("customer_email"),
	)
	if err != nil {
		t.Fatal(err)
	}
	l.Info("deep",
		slog.String("json_pw", `{"password":"json-pw-secret"}`),
		slog.String("single_tok", `{'token': 'single-tok-secret'}`),
		slog.Any("raw_msg", json.RawMessage(`{"api_key":"raw-msg-secret"}`)),
		slog.Any("node", node),
		slog.Any("holder", rawHolder{
			Body: json.RawMessage(`{"secret":"holder-body-secret"}`),
			List: []nestedCred{{First: "list-ok", Pass: "list-pw-secret"}},
			Dict: map[string]nestedCred{"k": {First: "map-ok", Pass: "map-pw-secret"}},
			Safe: "holder-safe",
		}),
		slog.Any("norm_map", map[string]string{"PRIVATE-KEY": "norm-priv-secret", "Customer_Email": "bob@example.com"}),
	)
	out := buf.String()
	for _, leak := range []string{
		"json-pw-secret", "single-tok-secret", "raw-msg-secret",
		"struct-pw-secret", "hidden-json-minus", "struct-apikey-secret",
		"alice@example.com", "holder-body-secret", "list-pw-secret",
		"map-pw-secret", "norm-priv-secret", "bob@example.com",
	} {
		if strings.Contains(out, leak) {
			t.Fatalf("secret %q leaked: %s", leak, out)
		}
	}
	if !strings.Contains(out, "public-first") || !strings.Contains(out, "holder-safe") {
		t.Fatalf("safe fields dropped: %s", out)
	}
	if !strings.Contains(out, `"Ptr":"public-first"`) {
		t.Fatalf("false cycle on &s.FirstField: %s", out)
	}
	if !strings.Contains(out, `"Next":"<cycle>"`) {
		t.Fatalf("missing cycle marker on self-pointer: %s", out)
	}
}

type logValuerGroup struct{}

func (logValuerGroup) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("password", "lv-pw-secret"),
		slog.String("note", "lv-safe"),
		slog.String("conn", "mysqluser:mysqlpw@tcp(127.0.0.1:3306)/app"),
	)
}

type sneakyStringer struct {
	Password string
	User     string
}

func (sneakyStringer) String() string { return "harmless" }

type opaqueStringer struct {
	secret string
}

func (opaqueStringer) String() string { return "safe-opaque" }

type jsonMarshalerErr struct{ token string }

func (j jsonMarshalerErr) Error() string { return "benign error" }
func (j jsonMarshalerErr) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"token": j.token, "ok": "yes"})
}

func TestLoggerLogValuerStringerJSONMarshalerAndNewPatterns(t *testing.T) {
	var buf bytes.Buffer
	l, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter(&buf))
	if err != nil {
		t.Fatal(err)
	}
	l.Info("patterns",
		slog.Any("lv", logValuerGroup{}),
		slog.Any("sneaky", sneakyStringer{Password: "sneaky-pw", User: "alice"}),
		slog.Any("opaque", opaqueStringer{secret: "never-shown"}),
		slog.Any("jerr", jsonMarshalerErr{token: "jm-tok-secret"}),
		slog.String("dsn", "postgres://u:p@db/app"),
		slog.String("mysql", "app:mysecret@tcp(10.0.0.1:3306)/orders"),
		slog.String("pk", "private_key=abc123"),
		slog.String("pem", "-----BEGIN RSA PRIVATE KEY-----\nMII..."),
		slog.String("clean", "plain-public-text"),
	)
	out := buf.String()
	for _, leak := range []string{
		"lv-pw-secret", "mysqlpw", "sneaky-pw", "never-shown", "jm-tok-secret",
		"postgres://u:p@db/app", "mysecret", "abc123", "BEGIN RSA PRIVATE KEY",
	} {
		if strings.Contains(out, leak) {
			t.Fatalf("secret %q leaked: %s", leak, out)
		}
	}
	for _, keep := range []string{"lv-safe", "alice", "safe-opaque", "plain-public-text", `"ok":"yes"`} {
		if !strings.Contains(out, keep) {
			t.Fatalf("expected %q preserved: %s", keep, out)
		}
	}
}
