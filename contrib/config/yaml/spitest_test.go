package yaml_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/RunningShrimp/ggo/contrib/config/yaml"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestFileSourceSPI(t *testing.T) {
	spitest.TestConfigSource(t, func(t *testing.T) spi.ConfigSource {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("port: 8080\n"), 0600); err != nil {
			t.Fatal(err)
		}
		src, err := yaml.NewFileSource(yaml.WithRoot(dir), yaml.WithFile("config.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return src
	})
}
