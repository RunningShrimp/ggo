package config_test

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/config"
)

type memSource struct {
	name     string
	init     spi.ConfigEvent
	ch       chan spi.ConfigEvent
	watchErr error
}

func (m *memSource) Name() string                                  { return m.name }
func (m *memSource) Load(context.Context) (spi.ConfigEvent, error) { return m.init, nil }
func (m *memSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
	if m.watchErr != nil {
		return nil, m.watchErr
	}
	return m.ch, nil
}

type validatedCfg struct {
	Host       string        `json:"host" default:"127.0.0.1"`
	MaxItems   int           `json:"max_items" default:"10"`
	Timeout    time.Duration `json:"timeout" default:"5s"`
	ListenAddr netip.Addr    `json:"listen_addr"`
	HMACSecret string        `json:"hmac_secret" secret:"true"`
}

func (c *validatedCfg) Validate() error {
	if c.MaxItems <= 0 {
		return errors.New("max_items must be positive")
	}
	return nil
}

func TestLoadJSONEnvDurationAndTextUnmarshaler(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.json")
	if err := os.WriteFile(base, []byte(`{"host":"example.com","timeout":"12s","listen_addr":"10.0.0.1","max_items":25}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_HMAC_SECRET", "s3cr3t-value")

	cfg, err := config.Load[validatedCfg](
		config.WithFile(base),
		config.WithEnvPrefix("APP"),
	)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Host != "example.com" || cfg.MaxItems != 25 || cfg.Timeout != 12*time.Second {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if cfg.ListenAddr.String() != "10.0.0.1" {
		t.Fatalf("TextUnmarshaler ListenAddr = %v, want 10.0.0.1", cfg.ListenAddr)
	}
	if cfg.HMACSecret != "s3cr3t-value" {
		t.Fatalf("HMACSecret = %q, want s3cr3t-value", cfg.HMACSecret)
	}
}

func TestLoadEnvAcronymAndParseErrorFailFast(t *testing.T) {
	type acronymCfg struct {
		HMACSecret string `default:""`
		HTTPPort   int    `default:"8080"`
	}
	t.Setenv("SVC_HMAC_SECRET", "topsecret")
	t.Setenv("SVC_HTTP_PORT", "9090")
	cfg, err := config.Load[acronymCfg](config.WithEnvPrefix("SVC"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HMACSecret != "topsecret" || cfg.HTTPPort != 9090 {
		t.Fatalf("acronym mapping failed: %+v", cfg)
	}

	t.Setenv("SVC_HTTP_PORT", "not-an-int")
	if _, err := config.Load[acronymCfg](config.WithEnvPrefix("SVC")); err == nil {
		t.Fatal("expected error for invalid env int, got nil")
	}

	type badDefaultCfg struct {
		Port int `default:"oops"`
	}
	if _, err := config.Load[badDefaultCfg](); err == nil {
		t.Fatal("expected error for invalid default tag, got nil")
	}
}

func TestLoadSecretFileRootAndSizeLimit(t *testing.T) {
	dir := t.TempDir()
	type secretCfg struct {
		Token string `secretfile:"api.token"`
	}
	if err := os.WriteFile(filepath.Join(dir, "api.token"), []byte("tok-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load[secretCfg](config.WithSecretRoot(dir))
	if err != nil {
		t.Fatalf("Load secretfile failed: %v", err)
	}
	if cfg.Token != "tok-123" {
		t.Fatalf("Token = %q, want tok-123", cfg.Token)
	}

	// Exceeds 64 KiB cap.
	big := strings.Repeat("a", 65*1024)
	if err := os.WriteFile(filepath.Join(dir, "api.token"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load[secretCfg](config.WithSecretRoot(dir)); err == nil {
		t.Fatal("expected error for oversized secretfile")
	}

	// Path escape outside os.Root.
	type escCfg struct {
		Token string `secretfile:"../escape"`
	}
	if _, err := config.Load[escCfg](config.WithSecretRoot(dir)); err == nil {
		t.Fatal("expected error for secretfile escaping root")
	}
}

func TestRedactRecursive(t *testing.T) {
	type Embedded struct {
		APIKey string `json:"api_key" secret:"true"`
		Public string `json:"public"`
	}
	type Nested struct {
		Token string `json:"token" mask:"true"`
		Note  string `json:"note"`
	}
	type Root struct {
		Embedded
		Ptr    *Nested           `json:"ptr"`
		Slice  []Nested          `json:"slice"`
		Labels map[string]Nested `json:"labels"`
	}

	v := &Root{
		Embedded: Embedded{APIKey: "raw-key", Public: "hello"},
		Ptr:      &Nested{Token: "tok-ptr", Note: "ok-ptr"},
		Slice:    []Nested{{Token: "tok-slice", Note: "ok-slice"}},
		Labels:   map[string]Nested{"a": {Token: "tok-map", Note: "ok-map"}},
	}
	m := config.Redact(v)
	if m["api_key"] != "***REDACTED***" || m["public"] != "hello" {
		t.Fatalf("embedded redact mismatch: %#v", m)
	}
	ptrMap := m["ptr"].(map[string]any)
	if ptrMap["token"] != "***REDACTED***" || ptrMap["note"] != "ok-ptr" {
		t.Fatalf("ptr redact mismatch: %#v", ptrMap)
	}
	sliceList := m["slice"].([]any)
	sliceItem := sliceList[0].(map[string]any)
	if sliceItem["token"] != "***REDACTED***" || sliceItem["note"] != "ok-slice" {
		t.Fatalf("slice redact mismatch: %#v", sliceItem)
	}
	labels := m["labels"].(map[string]any)
	lblItem := labels["a"].(map[string]any)
	if lblItem["token"] != "***REDACTED***" || lblItem["note"] != "ok-map" {
		t.Fatalf("map redact mismatch: %#v", lblItem)
	}
}

func TestDynamicWatchRejectsInvalidAndOutOfOrder(t *testing.T) {
	ch := make(chan spi.ConfigEvent, 4)
	src := &memSource{
		name: "mem",
		init: spi.ConfigEvent{Data: []byte(`{"max_items":100}`), Format: spi.FormatJSON, Version: "2"},
		ch:   ch,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var errCount atomic.Int32
	dyn, err := config.Watch[validatedCfg](ctx, src, func(error) { errCount.Add(1) })
	if err != nil {
		t.Fatalf("Watch failed: %v", err)
	}
	if got := dyn.Get().MaxItems; got != 100 {
		t.Fatalf("initial MaxItems = %d, want 100", got)
	}

	// Out-of-order version must be rejected and keep 100.
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":50}`), Format: spi.FormatJSON, Version: "1"}
	// Invalid value must be rejected and keep 100.
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":-1}`), Format: spi.FormatJSON, Version: "3"}
	// Valid higher version must apply.
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":200}`), Format: spi.FormatJSON, Version: "4"}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if dyn.Get().MaxItems == 200 && errCount.Load() >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("final MaxItems=%d errCount=%d, want 200 and >=2", dyn.Get().MaxItems, errCount.Load())
}

func TestConfigReviewFixesPrecisionRootRedactAndBitWidth(t *testing.T) {
	// Finding 2: int64/uint64 precision above 2^53.
	type bigNums struct {
		I64 int64  `json:"i64"`
		U64 uint64 `json:"u64"`
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "big.json")
	if err := os.WriteFile(p, []byte(`{"i64":9007199254740993,"u64":18446744073709551615}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bn, err := config.Load[bigNums](config.WithFile(p))
	if err != nil {
		t.Fatalf("Load bigNums failed: %v", err)
	}
	if bn.I64 != 9007199254740993 || bn.U64 != 18446744073709551615 {
		t.Fatalf("precision lost: %+v", bn)
	}

	// Finding 3: secretfile fails closed without WithSecretRoot.
	type secOnly struct {
		Tok string `secretfile:"api.token"`
	}
	if _, err := config.Load[secOnly](); err == nil {
		t.Fatal("expected secretfile without WithSecretRoot to fail closed")
	}

	// Finding 4: Redact handles struct{}{}, non-struct T, time.Time/netip.Addr, and map/slice cycles.
	if m := config.Redact(&struct{}{}); m == nil || len(m) != 0 {
		t.Fatalf("Redact(struct{}{}) = %#v, want empty map", m)
	}
	n := 42
	if m := config.Redact(&n); m != nil {
		t.Fatalf("Redact(&int) = %#v, want nil", m)
	}
	type richCfg struct {
		When time.Time      `json:"when"`
		Addr netip.Addr     `json:"addr"`
		Loop map[string]any `json:"loop"`
		S    []any          `json:"s"`
	}
	loopMap := map[string]any{}
	loopMap["self"] = loopMap
	loopSlice := make([]any, 1)
	loopSlice[0] = loopSlice
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	rm := config.Redact(&richCfg{When: now, Addr: netip.MustParseAddr("127.0.0.1"), Loop: loopMap, S: loopSlice})
	if rm["when"] != now || rm["addr"].(netip.Addr).String() != "127.0.0.1" {
		t.Fatalf("expected time.Time/netip.Addr preserved, got %#v", rm)
	}
	if rm["loop"].(map[string]any)["self"] != "<cycle>" {
		t.Fatalf("expected map cycle marker, got %#v", rm["loop"])
	}
	if rm["s"].([]any)[0] != "<cycle>" {
		t.Fatalf("expected slice cycle marker, got %#v", rm["s"])
	}

	// Finding 5: narrow integer bit width overflow rejected.
	type narrow struct {
		Small int8 `default:"200"`
	}
	if _, err := config.Load[narrow](); err == nil {
		t.Fatal("expected int8 overflow error for default 200")
	}
}

func TestConfigStage1ReviewFixes(t *testing.T) {
	// 1. Load rejects unsupported format (FormatYAML).
	type simple struct {
		MaxItems int `json:"max_items" default:"10"`
	}
	yamlSrc := &memSource{
		name: "yaml",
		init: spi.ConfigEvent{Data: []byte("max_items: 20"), Format: spi.FormatYAML, Version: "1"},
	}
	if _, err := config.Load[simple](config.WithSource(yamlSrc)); err == nil {
		t.Fatal("expected Load to reject FormatYAML")
	}

	// 2. Watch returns (nil, err) when src.Watch fails.
	wantErr := errors.New("watch boom")
	failSrc := &memSource{
		name:     "fail-watch",
		init:     spi.ConfigEvent{Data: []byte(`{"max_items":1}`), Format: spi.FormatJSON, Version: "1"},
		watchErr: wantErr,
	}
	if d, err := config.Watch[simple](context.Background(), failSrc, nil); d != nil || !errors.Is(err, wantErr) {
		t.Fatalf("Watch on error = (%v, %v), want (nil, %v)", d, err, wantErr)
	}

	// 3. applyJSON rejects trailing garbage and unknown fields while preserving old Dynamic snapshot.
	ch := make(chan spi.ConfigEvent, 8)
	dynSrc := &memSource{
		name: "dyn",
		init: spi.ConfigEvent{Data: []byte(`{"max_items":10}`), Format: spi.FormatJSON, Version: "10"},
		ch:   ch,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var errCount atomic.Int32
	dyn, err := config.Watch[simple](ctx, dynSrc, func(error) { errCount.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	// Empty version must NOT overwrite version "10".
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":99}`), Format: spi.FormatJSON, Version: ""}
	// Trailing garbage must be rejected.
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":98} {"extra":1}`), Format: spi.FormatJSON, Version: "11"}
	// Unknown field must be rejected.
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":97,"typo_field":1}`), Format: spi.FormatJSON, Version: "12"}
	// Semver ordering: set baseline "1.9.0" then verify "1.10.0" > "1.9.0" and "v1.11.0" > "1.10.0".
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":25}`), Format: spi.FormatJSON, Version: "13"}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if dyn.Get().MaxItems == 25 && errCount.Load() == 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if dyn.Get().MaxItems != 25 || errCount.Load() != 3 {
		t.Fatalf("after invalid reloads: MaxItems=%d errCount=%d, want 25 and 3", dyn.Get().MaxItems, errCount.Load())
	}

	// Semver test on fresh Dynamic starting at "1.9.0".
	svCh := make(chan spi.ConfigEvent, 4)
	svSrc := &memSource{
		name: "semver",
		init: spi.ConfigEvent{Data: []byte(`{"max_items":9}`), Format: spi.FormatJSON, Version: "1.9.0"},
		ch:   svCh,
	}
	var svErrs atomic.Int32
	svDyn, err := config.Watch[simple](ctx, svSrc, func(error) { svErrs.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	svCh <- spi.ConfigEvent{Data: []byte(`{"max_items":10}`), Format: spi.FormatJSON, Version: "1.10.0"}
	svCh <- spi.ConfigEvent{Data: []byte(`{"max_items":11}`), Format: spi.FormatJSON, Version: "v1.11.0"}
	svCh <- spi.ConfigEvent{Data: []byte(`{"max_items":1}`), Format: spi.FormatJSON, Version: "v1.9.9"}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svDyn.Get().MaxItems == 11 && svErrs.Load() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if svDyn.Get().MaxItems != 11 || svErrs.Load() != 1 {
		t.Fatalf("semver watch: MaxItems=%d errs=%d, want 11 and 1", svDyn.Get().MaxItems, svErrs.Load())
	}

	// 4. d.loop recovers panics in validator and onErr and continues processing.
	pCh := make(chan spi.ConfigEvent, 4)
	pSrc := &memSource{
		name: "panic",
		init: spi.ConfigEvent{Data: []byte(`{"max_items":1}`), Format: spi.FormatJSON, Version: "1"},
		ch:   pCh,
	}
	var panicErrs atomic.Int32
	pDyn, err := config.Watch[simple](ctx, pSrc, func(error) {
		if panicErrs.Add(1) == 1 {
			panic("onErr boom")
		}
	}, config.WithValidator(func(v any) error {
		if v.(*simple).MaxItems == 2 {
			panic("validator boom")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	pCh <- spi.ConfigEvent{Data: []byte(`{"max_items":2}`), Format: spi.FormatJSON, Version: "2"}
	pCh <- spi.ConfigEvent{Data: []byte(`{"max_items":3}`), Format: spi.FormatJSON, Version: "3"}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pDyn.Get().MaxItems == 3 && panicErrs.Load() == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("panic recovery: MaxItems=%d panicErrs=%d, want 3 and 1", pDyn.Get().MaxItems, panicErrs.Load())
}

func TestConfigNonStructEmbeddedSecretWatchAndPtrStruct(t *testing.T) {
	// Non-struct T returns error instead of panicking.
	if _, err := config.Load[int](); err == nil {
		t.Fatal("expected non-struct Load[int] to fail")
	}

	// Embedded struct tagged secret:"true" must be redacted, not flattened.
	type SecretEmb struct {
		Password string `json:"password"`
	}
	type Parent struct {
		SecretEmb `json:"secret_emb" secret:"true"`
		Public    string `json:"public"`
	}
	redacted := config.Redact(&Parent{SecretEmb: SecretEmb{Password: "shh"}, Public: "ok"})
	if redacted["secret_emb"] != "***REDACTED***" || redacted["password"] != nil {
		t.Fatalf("embedded secret leaked: %#v", redacted)
	}

	// Watch rejects typed-nil source via contract.IsNil.
	if _, err := config.Watch[validatedCfg](t.Context(), (*memSource)(nil), nil); err == nil {
		t.Fatal("expected typed-nil source to fail")
	}

	// Watch applies WithSource/WithSources layers and rejects OnChange(nil).
	type layered struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	base := &memSource{name: "base", init: spi.ConfigEvent{Data: []byte(`{"host":"base.local","port":80}`), Format: spi.FormatJSON}}
	ch := make(chan spi.ConfigEvent, 2)
	dynSrc := &memSource{name: "dyn", init: spi.ConfigEvent{Data: []byte(`{"port":8080}`), Format: spi.FormatJSON, Version: "1"}, ch: ch}
	d, err := config.Watch[layered](t.Context(), dynSrc, nil, config.WithSource(base))
	if err != nil {
		t.Fatal(err)
	}
	if d.Get().Host != "base.local" || d.Get().Port != 8080 {
		t.Fatalf("watch layered init = %+v", d.Get())
	}
	unsub := d.OnChange(nil)
	unsub()
	ch <- spi.ConfigEvent{Data: []byte(`{"port":9090}`), Format: spi.FormatJSON, Version: "2"}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && d.Get().Port != 9090 {
		time.Sleep(5 * time.Millisecond)
	}
	if d.Get().Host != "base.local" || d.Get().Port != 9090 {
		t.Fatalf("watch layered reload = %+v", d.Get())
	}

	// Pointer-to-struct fields in walk and fixDurations, plus self-referential safety.
	type Sub struct {
		Timeout time.Duration `json:"timeout" default:"3s"`
		Host    string        `json:"host"`
	}
	type Optional struct {
		Flag bool `json:"flag"`
	}
	type Node struct {
		Next *Node `json:"next"`
		Name string
	}
	type RootPtr struct {
		Sub  *Sub      `json:"sub"`
		Opt  *Optional `json:"opt"`
		Node *Node     `json:"node"`
	}
	t.Setenv("PTR_SUB_HOST", "env.local")
	src := &memSource{name: "ptr", init: spi.ConfigEvent{Data: []byte(`{"sub":{"timeout":"7s"}}`), Format: spi.FormatJSON}}
	got, err := config.Load[RootPtr](config.WithSource(src), config.WithEnvPrefix("PTR"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Sub == nil || got.Sub.Timeout != 7*time.Second || got.Sub.Host != "env.local" || got.Opt != nil || got.Node != nil {
		t.Fatalf("ptr struct load = %+v", got)
	}
}

func TestConfigRedactShadowingCycleJSONMinusPtrScalarsAndPreRelease(t *testing.T) {
	// Redact(nil) is safe.
	if got := config.Redact[validatedCfg](nil); got != nil {
		t.Fatalf("Redact(nil) = %#v, want nil", got)
	}

	// json:"-" omitted (including when it is the only exported field),
	// &s.FirstField is not flagged as a cycle, and outer field shadows embedded.
	type onlyHidden struct {
		Secret string `json:"-"`
	}
	if m := config.Redact(&onlyHidden{Secret: "never-leak"}); len(m) != 0 {
		t.Fatalf("onlyHidden leaked: %#v", m)
	}
	type Embedded struct {
		Shared string `json:"shared" secret:"true"`
		Base   string `json:"base"`
	}
	type shadowRoot struct {
		Shared string  `json:"shared"`
		First  string  `json:"first"`
		Ptr    *string `json:"ptr"`
		Hidden string  `json:"-"`
		Embedded
	}
	sr := &shadowRoot{
		Shared:   "outer-visible",
		First:    "hello",
		Hidden:   "do-not-leak",
		Embedded: Embedded{Shared: "inner-secret", Base: "from-base"},
	}
	sr.Ptr = &sr.First
	rm := config.Redact(sr)
	if _, leaked := rm["Hidden"]; leaked {
		t.Fatalf("json:\"-\" field leaked under struct field name: %#v", rm)
	}
	if rm["shared"] != "outer-visible" {
		t.Fatalf("outer field did not shadow embedded field: %#v", rm)
	}
	if rm["base"] != "from-base" {
		t.Fatalf("embedded field missing: %#v", rm)
	}
	if rm["ptr"] != "hello" {
		t.Fatalf("false cycle on &s.FirstField: %#v", rm)
	}
	type nilEmbRoot struct {
		*Embedded
		Keep string `json:"keep"`
	}
	if nm := config.Redact(&nilEmbRoot{Keep: "ok"}); len(nm) != 1 || nm["keep"] != "ok" {
		t.Fatalf("nil embedded struct pointer should be omitted: %#v", nm)
	}

	// Pointer-to-scalar defaults/env and *time.Duration + case-insensitive JSON duration.
	type ptrScalars struct {
		Port    *int           `json:"port" default:"8080"`
		Name    *string        `json:"name"`
		Enabled *bool          `json:"enabled" default:"true"`
		Timeout *time.Duration `json:"timeout"`
	}
	t.Setenv("PS_NAME", "svc-name")
	src := &memSource{
		name: "ps",
		init: spi.ConfigEvent{Data: []byte(`{"TIMEOUT":"9s"}`), Format: spi.FormatJSON},
	}
	ps, err := config.Load[ptrScalars](config.WithSource(src), config.WithEnvPrefix("PS"))
	if err != nil {
		t.Fatalf("Load ptrScalars failed: %v", err)
	}
	if ps.Port == nil || *ps.Port != 8080 ||
		ps.Name == nil || *ps.Name != "svc-name" ||
		ps.Enabled == nil || !*ps.Enabled ||
		ps.Timeout == nil || *ps.Timeout != 9*time.Second {
		t.Fatalf("ptrScalars mismatch: %+v", ps)
	}

	// SemVer pre-release ordering: 1.0.0-alpha.2 < 1.0.0-alpha.10 < 1.0.0 < 1.10.0-rc.1.
	ch := make(chan spi.ConfigEvent, 8)
	verSrc := &memSource{
		name: "semver-pre",
		init: spi.ConfigEvent{Data: []byte(`{"max_items":1}`), Format: spi.FormatJSON, Version: "1.0.0-alpha.2"},
		ch:   ch,
	}
	var rejects atomic.Int32
	dyn, err := config.Watch[validatedCfg](t.Context(), verSrc, func(error) { rejects.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":2}`), Format: spi.FormatJSON, Version: "1.0.0-alpha.10"}
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":3}`), Format: spi.FormatJSON, Version: "1.0.0-alpha.3"} // reject
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":4}`), Format: spi.FormatJSON, Version: "1.0.0"}
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":5}`), Format: spi.FormatJSON, Version: "1.0.0+build.99"} // reject
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":6}`), Format: spi.FormatJSON, Version: "1.10.0-rc.1"}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if dyn.Get().MaxItems == 6 && rejects.Load() == 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("semver pre-release watch: MaxItems=%d rejects=%d, want 6 and 2", dyn.Get().MaxItems, rejects.Load())
}

type secretTM struct {
	Host  string `json:"host"`
	Token string `json:"token" secret:"true"`
}

func (s *secretTM) MarshalText() ([]byte, error) { return []byte(s.Host + ":" + s.Token), nil }

func TestConfigGovernanceFixesRedactDurationsVersionsAndLifecycle(t *testing.T) {
	// TextMarshaler with secret field (including non-addressable slice elem) and *url.Userinfo.
	type tmRoot struct {
		Creds []secretTM    `json:"creds"`
		User  *url.Userinfo `json:"user"`
	}
	rm := config.Redact(&tmRoot{
		Creds: []secretTM{{Host: "db", Token: "tm-secret"}},
		User:  url.UserPassword("alice", "url-pw-secret"),
	})
	credMap := rm["creds"].([]any)[0].(map[string]any)
	if credMap["token"] != "***REDACTED***" || credMap["host"] != "db" {
		t.Fatalf("TextMarshaler secret leaked: %#v", credMap)
	}
	userMap := rm["user"].(map[string]any)
	if userMap["password"] != "***REDACTED***" || userMap["username"] != "alice" {
		t.Fatalf("url.Userinfo password leaked: %#v", userMap)
	}

	// fixDurations handles recursive struct cycles and slices/maps of structs.
	type durItem struct {
		Wait time.Duration `json:"wait"`
	}
	type durNode struct {
		Next  *durNode           `json:"next"`
		Items []durItem          `json:"items"`
		Dict  map[string]durItem `json:"dict"`
	}
	src := &memSource{
		name: "dur",
		init: spi.ConfigEvent{
			Data:   []byte(`{"items":[{"wait":"2s"}],"dict":{"k":{"wait":"3s"}}}`),
			Format: spi.FormatJSON,
		},
	}
	dn, err := config.Load[durNode](config.WithSource(src))
	if err != nil {
		t.Fatal(err)
	}
	if dn.Items[0].Wait != 2*time.Second || dn.Dict["k"].Wait != 3*time.Second {
		t.Fatalf("duration traversal failed: %+v", dn)
	}

	// Non-SemVer digests (MD5/SHA-1/UUID) accept any changed version even if lexicographically smaller.
	ch := make(chan spi.ConfigEvent, 4)
	digestSrc := &memSource{
		name: "md5",
		init: spi.ConfigEvent{Data: []byte(`{"max_items":1}`), Format: spi.FormatJSON, Version: strings.Repeat("f", 32)},
		ch:   ch,
	}
	var hookCalls atomic.Int32
	dyn, err := config.Watch[validatedCfg](
		t.Context(), digestSrc, nil,
		config.WithOnChange(func(_, next *validatedCfg) error {
			hookCalls.Add(int32(next.MaxItems))
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":2}`), Format: spi.FormatJSON, Version: strings.Repeat("0", 32)}
	ch <- spi.ConfigEvent{Data: []byte(`{"max_items":3}`), Format: spi.FormatJSON, Version: "00000000-0000-0000-0000-000000000001"}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && dyn.Get().MaxItems != 3 {
		time.Sleep(5 * time.Millisecond)
	}
	if dyn.Get().MaxItems != 3 || hookCalls.Load() != 5 {
		t.Fatalf("digest/WithOnChange mismatch: max=%d hooks=%d", dyn.Get().MaxItems, hookCalls.Load())
	}
	dyn.Close()
	dyn.Wait()
}
