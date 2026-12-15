package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type dbConfig struct {
	Host        string   `json:"host" default:"localhost" validate:"required"`
	MaxOpenConn int      `json:"maxOpenConn" default:"10" validate:"gte=1,lte=500"`
	Replicas    []string `json:"replicas"`
}

type appConfig struct {
	Name   string   `json:"name" default:"demo" validate:"required"`
	Env    string   `json:"env"`
	Debug  bool     `json:"debug"`
	DB     dbConfig `json:"db"`
	Token  string   `json:"token" secret:"true"`
	Driver string   `json:"driver" secretfile:""`
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load[appConfig]()
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if cfg.Name != "demo" || cfg.DB.Host != "localhost" || cfg.DB.MaxOpenConn != 10 {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
}

func TestLoadJSONAndRedact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := `{"name":"orders","debug":true,"db":{"host":"db.prod","maxOpenConn":42,"replicas":["r1","r2"]},"token":"s3cr3t"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load[appConfig](WithFile(path))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DB.MaxOpenConn != 42 || len(cfg.DB.Replicas) != 2 || cfg.DB.Replicas[1] != "r2" {
		t.Fatalf("json merge wrong: %+v", cfg)
	}
	red := Redact(cfg)
	token := red["token"]
	if token != redacted {
		t.Fatalf("token not redacted: %v", token)
	}
	db := red["db"].(map[string]any)
	if db["host"] != "db.prod" {
		t.Fatalf("nested non-secret lost: %v", db)
	}
}

func TestLoadYAMLSubset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := `# 顶部注释
name: orders   # 行内注释
debug: false
db:
  host: "db.y"
  maxOpenConn: 7
  replicas:
    - r1
    - r2
token: abc
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load[appConfig](WithFile(path))
	if err != nil {
		t.Fatalf("Load yaml: %v", err)
	}
	if cfg.Name != "orders" || cfg.DB.Host != "db.y" || cfg.DB.MaxOpenConn != 7 {
		t.Fatalf("yaml scalars wrong: %+v", cfg)
	}
	if len(cfg.DB.Replicas) != 2 || cfg.DB.Replicas[0] != "r1" {
		t.Fatalf("yaml list wrong: %+v", cfg.DB.Replicas)
	}
}

type yamlTagged struct {
	JWT struct {
		HMACSecret string `yaml:"hmacSecret" secret:"true"`
	} `yaml:"jwt"`
	MaxOpen int `yaml:"maxOpen" default:"5"`
}

// TestYAMLTagFallbackKey 证缺 json tag 时键名回退 yaml tag：env 名、文件键与 Redact 同口径。
func TestYAMLTagFallbackKey(t *testing.T) {
	t.Setenv("APP_JWT_HMAC_SECRET", "from-env")
	t.Setenv("APP_MAX_OPEN", "7")
	cfg, err := Load[yamlTagged](WithEnvPrefix("APP"))
	if err != nil {
		t.Fatalf("Load env: %v", err)
	}
	if cfg.JWT.HMACSecret != "from-env" || cfg.MaxOpen != 7 {
		t.Fatalf("yaml tag fallback env wrong: %+v", cfg)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "jwt:\n  hmacSecret: from-file\nmaxOpen: 9\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Load[yamlTagged](WithFile(path))
	if err != nil {
		t.Fatalf("Load file: %v", err)
	}
	if cfg2.JWT.HMACSecret != "from-file" || cfg2.MaxOpen != 9 {
		t.Fatalf("yaml tag fallback file wrong: %+v", cfg2)
	}
	red := Redact(cfg2)
	if red["maxOpen"] != 9 {
		t.Fatalf("redact key must use yaml tag: %v", red)
	}
	jwt, ok := red["jwt"].(map[string]any)
	if !ok || jwt["hmacSecret"] != redacted {
		t.Fatalf("nested yaml tag redact wrong: %v", red)
	}
}

func TestLoadEnvDiffFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.json")
	if err := os.WriteFile(base, []byte(`{"name":"base","db":{"host":"h1","maxOpenConn":5}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "config.prod.json")
	if err := os.WriteFile(envFile, []byte(`{"env":"prod","db":{"host":"h2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load[appConfig](WithFile(base), WithEnv("prod"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Env != "prod" || cfg.DB.Host != "h2" || cfg.DB.MaxOpenConn != 5 {
		t.Fatalf("env-diff merge wrong: %+v", cfg)
	}
}

func TestLoadEnvVarOverride(t *testing.T) {
	t.Setenv("APP_NAME", "fromenv")
	t.Setenv("APP_DB_MAX_OPEN_CONN", "99")
	t.Setenv("APP_DB_HOST", "envhost")
	cfg, err := Load[appConfig](WithEnvPrefix("APP"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Name != "fromenv" || cfg.DB.MaxOpenConn != 99 || cfg.DB.Host != "envhost" {
		t.Fatalf("env override wrong: %+v", cfg)
	}
}

type mountedSecret struct {
	Driver string `secretfile:"${GGO_TEST_SECRET_PATH}"`
}

func TestLoadSecretFile(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "driver.txt")
	if err := os.WriteFile(secret, []byte("pgpass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GGO_TEST_SECRET_PATH", secret)

	cfg, err := Load[mountedSecret]()
	if err != nil {
		t.Fatalf("Load secret: %v", err)
	}
	if cfg.Driver != "pgpass" {
		t.Fatalf("secret content wrong: %q", cfg.Driver)
	}
	if Redact(cfg)["driver"] != redacted {
		t.Fatalf("secretfile field must redact: %v", Redact(cfg)["driver"])
	}

	t.Setenv("GGO_TEST_SECRET_PATH", filepath.Join(dir, "missing.txt"))
	if _, err := Load[mountedSecret](); err == nil || !strings.Contains(err.Error(), "read secret") {
		t.Fatalf("missing secret must error: %v", err)
	}
}

func TestLoadValidationFailureReports(t *testing.T) {
	type bad struct {
		Name  string `json:"name" validate:"required"`
		Count int    `json:"count" validate:"gte=1,lte=10"`
	}
	_, err := Load[bad]()
	if err == nil {
		t.Fatal("validation must fail on zero value")
	}
	if !strings.Contains(err.Error(), "name: required") || !strings.Contains(err.Error(), "count: gte=1 violated") {
		t.Fatalf("violations missing: %v", err)
	}
}

func TestLoadMissingFilePolicy(t *testing.T) {
	if _, err := Load[appConfig](WithFile("/nonexistent/config.json")); err == nil {
		t.Fatal("missing file must error by default")
	}
	if _, err := Load[appConfig](WithFile("/nonexistent/config.json"), WithAllowMissingFile()); err != nil {
		t.Fatalf("allowMissing: %v", err)
	}
}

func TestEnvDiffPathTraversal(t *testing.T) {
	if got := envDiffPath("/x/config.json", "../etc"); got != "" {
		t.Fatalf("traversal env must be rejected, got %q", got)
	}
	if got := envDiffPath("/x/config.json", "prod"); got != "/x/config.prod.json" {
		t.Fatalf("envDiffPath wrong: %q", got)
	}
}
