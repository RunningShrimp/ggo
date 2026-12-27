package config_test

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/config"
)

func TestDynamicOnChangeRollbackOnError(t *testing.T) { testRollback(t, false) }
func TestDynamicOnChangeRollbackOnPanic(t *testing.T) { testRollback(t, true) }

func testRollback(t *testing.T, panicOnApply bool) {
	t.Helper()
	type settings struct{ Level slog.Level }
	src := &memSource{name: "mem", init: spi.ConfigEvent{Data: []byte(`{"Level":"INFO"}`), Version: "1"}, ch: make(chan spi.ConfigEvent, 2)}
	errs := make(chan error, 2)
	d, err := config.Watch[settings](t.Context(), src, func(err error) { errs <- err })
	if err != nil {
		t.Fatal(err)
	}
	original := d.Get()
	var got []string
	var level slog.LevelVar
	d.OnChange(func(prev, next *settings) error {
		if d.Get() != original {
			return errors.New("snapshot published before commit")
		}
		got = append(got, "A "+next.Level.String())
		level.Set(next.Level)
		return nil
	})
	d.OnChange(func(prev, next *settings) error {
		got = append(got, "B "+next.Level.String())
		if next.Level == slog.LevelInfo {
			panic("rollback failed")
		}
		return nil
	})
	rejected := errors.New("rules rejected")
	remove := d.OnChange(func(prev, next *settings) error {
		if level.Level() != slog.LevelDebug {
			return errors.New("unexpected log level")
		}
		if panicOnApply {
			panic(rejected)
		}
		return rejected
	})
	update := spi.ConfigEvent{Data: []byte(`{"Level":"DEBUG"}`), Version: "2"}
	src.ch <- update
	select {
	case err := <-errs:
		if !strings.Contains(err.Error(), "rules rejected") || !strings.Contains(err.Error(), "rollback failed") || !panicOnApply && !errors.Is(err, rejected) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing rejection")
	}
	if d.Get() != original || level.Level() != slog.LevelInfo || !slices.Equal(got, []string{"A DEBUG", "B DEBUG", "B INFO", "A INFO"}) {
		t.Fatalf("rollback state: %v %v %v", d.Get(), level.Level(), got)
	}
	remove()
	remove()
	src.ch <- update // The failed version must be retryable.
	deadline := time.After(time.Second)
	for d.Get() == original {
		select {
		case err := <-errs:
			t.Fatal(err)
		case <-deadline:
			t.Fatal("retry failed")
		case <-time.After(time.Millisecond):
		}
	}
	if level.Level() != slog.LevelDebug || d.Get().Level != slog.LevelDebug {
		t.Fatal("retry not applied")
	}
}

func TestDynamicAcceptsChangedContentDigest(t *testing.T) {
	src := &memSource{name: "digest", init: spi.ConfigEvent{Data: []byte("{}"), Version: strings.Repeat("f", 64)}, ch: make(chan spi.ConfigEvent, 2)}
	errs := make(chan error, 2)
	d, err := config.Watch[validatedCfg](t.Context(), src, func(err error) { errs <- err })
	if err != nil {
		t.Fatal(err)
	}
	ev := spi.ConfigEvent{Data: []byte(`{"max_items":20}`), Version: strings.Repeat("a", 64)}
	src.ch <- ev
	src.ch <- ev
	select {
	case err := <-errs:
		if d.Get().MaxItems != 20 || !strings.Contains(err.Error(), "out-of-order") {
			t.Fatalf("digest order: %v, %v", d.Get(), err)
		}
	case <-time.After(time.Second):
		t.Fatal("duplicate digest not rejected")
	}
}

func TestConfigLoadLayeredPrecedence(t *testing.T) {
	type settings struct {
		Default                                    string `default:"tag"`
		Base, Env, Source, First, Second, Variable string
		Secret                                     string `secretfile:"token"`
	}
	dir, secrets := t.TempDir(), t.TempDir()
	write := func(dir, name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(dir, "app.json", `{"Base":"base","Env":"base","Source":"base"}`)
	write(dir, "app.prod.json", `{"Env":"env","Source":"env"}`)
	write(secrets, "token", "file\n")
	t.Setenv("GGO_LAYER_VARIABLE", "var")
	t.Setenv("GGO_LAYER_SECRET", "masked")
	memory := func(data string) spi.ConfigSource {
		return &memSource{name: "mem", init: spi.ConfigEvent{Data: []byte(data), Format: spi.FormatJSON}}
	}
	want := settings{"tag", "base", "env", "single", "first", "second", "var", "file"}
	validated := false
	got, err := config.LoadLayered[settings](
		config.WithRoot(dir), config.WithFile("app.json"), config.WithEnv("prod"),
		config.WithSource(memory(`{"Source":"single","First":"single"}`)),
		config.WithSources(memory(`{"First":"first","Second":"first"}`), memory(`{"Second":"second","Variable":"source","Secret":"source"}`)),
		config.WithEnvPrefix("GGO_LAYER"), config.WithSecretRoot(secrets),
		config.WithValidator(func(v any) error { validated = *v.(*settings) == want; return nil }),
	)
	if err != nil || !validated || *got != want {
		t.Fatalf("configuration %v, validated %v, err %v", got, validated, err)
	}
	if _, err := config.LoadLayered[validatedCfg](config.WithSources(memory(`{"max_items":-1}`))); err == nil {
		t.Fatal("Validate skipped")
	}
}

func TestConfigLoadLayeredRejectsEscapesAndBadSources(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(t.TempDir(), "data.json")
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(root, "app.prod.json")); err != nil {
		t.Fatal(err)
	}
	for _, opts := range [][]config.Option{
		{config.WithRoot(root), config.WithFile("app.json"), config.WithAllowMissingFile(), config.WithEnv("prod")},
		{config.WithRoot(root), config.WithFile(file)},
		{config.WithRoot("")}, {config.WithSources()}, {config.WithSources((*memSource)(nil))},
		{config.WithSources(&memSource{init: spi.ConfigEvent{Format: spi.FormatYAML, Data: []byte("a: b")}})},
	} {
		if _, err := config.LoadLayered[validatedCfg](opts...); err == nil {
			t.Fatal("unsupported layers accepted")
		}
	}
}

func TestConfigLayeredNamedScalars(t *testing.T) {
	type retries uint8
	type interval int16
	type enabled bool
	type weight float32
	type label string
	type Common struct {
		Retries  retries  `default:"9"`
		Interval interval `default:"-12"`
		Enabled  enabled  `default:"true"`
		Weight   weight   `default:"0.75"`
		Label    label    `default:"blue"`
	}
	type settings struct{ Common }
	t.Setenv("LAYERS_RETRIES", "11")
	v, err := config.LoadLayered[settings](config.WithEnvPrefix("LAYERS"))
	if err != nil || v.Common != (Common{11, -12, true, 0.75, "blue"}) {
		t.Fatalf("scalars %v %v", v, err)
	}
}
