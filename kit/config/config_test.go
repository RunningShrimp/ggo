package config_test

import (
	"context"
	"errors"
	"net/netip"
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
	name string
	init spi.ConfigEvent
	ch   chan spi.ConfigEvent
}

func (m *memSource) Name() string                                  { return m.name }
func (m *memSource) Load(context.Context) (spi.ConfigEvent, error) { return m.init, nil }
func (m *memSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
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
